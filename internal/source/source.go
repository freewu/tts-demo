// Package source 负责把「官方仓库源码」取到本地。
//
// IndexTTS 2 这类模型在 PyPI 上没有包，只能把官方仓库下载下来再
// `pip install -e` 装进专用 venv。GitHub 直连经常被 reset，这里和内嵌
// python 下载一样走镜像前缀，失败自动换下一个。
//
// 产物是 `$TTS_HOME/runtime/<name>/`，下载成功后写一个 `.tts-source.json`
// 作为「完整」标记：中途断了不会留下伪装成完整的目录。
package source

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/bluefrog/tts-manager/internal/events"
)

// mirrors 是 GitHub 代理前缀（空串 = 直连）。可用 TTS_GH_MIRROR 覆盖。
var mirrors = []string{"https://ghfast.top/", "https://ghproxy.net/", ""}

// marker 是下载完成标记，内容记着来源和大小。
const marker = ".tts-source.json"

// maxBytes 是解包上限：官方仓库源码几 MB，留足余量但不给压缩炸弹机会。
const maxBytes = 512 << 20

// Spec 描述要取哪份源码。
type Spec struct {
	// Repo 是 GitHub 仓库地址（`https://github.com/index-tts/index-tts`）。
	Repo string
	// Ref 是分支或 tag（`main` / `v2.0.0`）。
	Ref string
	// Dir 是落地目录。
	Dir string
	// Needed 是判「已经在了」的标志文件（相对 Dir，比如 `indextts/infer_v2.py`）。
	Needed string
}

// URL 拼出归档下载地址。
func (s Spec) URL() string {
	repo := strings.TrimSuffix(strings.TrimSpace(s.Repo), "/")
	if repo == "" {
		return ""
	}
	ref := strings.TrimSpace(s.Ref)
	if ref == "" {
		ref = "main"
	}
	return fmt.Sprintf("%s/archive/refs/%s/%s.tar.gz", repo, refKind(ref), ref)
}

// refKind 判断 ref 是 tag 还是分支（`v1.2.3` 这类当 tag）。
func refKind(ref string) string {
	if strings.HasPrefix(ref, "v") && strings.ContainsAny(ref[1:2], "0123456789") {
		return "tags"
	}
	// 带 `/` 的分支名（`feat/x`）走 heads 会 404，这里按原样用 heads
	return "heads"
}

// Ready 判断源码是否已经完整落地。
func (s Spec) Ready() bool {
	if s.Dir == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(s.Dir, marker)); err != nil {
		return false
	}
	if s.Needed == "" {
		return true
	}
	_, err := os.Stat(filepath.Join(s.Dir, filepath.FromSlash(s.Needed)))
	return err == nil
}

// Client 是下载用的 http 客户端（测试里替换）。
var Client = &http.Client{Timeout: 30 * time.Minute}

// MirrorList 返回当前生效的镜像前缀列表。
func MirrorList() []string {
	if raw := strings.TrimSpace(os.Getenv("TTS_GH_MIRROR")); raw != "" {
		out := []string{}
		for _, item := range strings.Split(raw, ",") {
			out = append(out, strings.TrimSpace(item))
		}
		return out
	}
	return append([]string{}, mirrors...)
}

// Ensure 确保源码在本地；已经完整就什么都不做。
func Ensure(spec Spec, bus *events.EventBus) error {
	if strings.TrimSpace(spec.Repo) == "" {
		return fmt.Errorf("没有配置源码仓库地址")
	}
	if strings.TrimSpace(spec.Dir) == "" {
		return fmt.Errorf("没有配置源码目录")
	}
	if spec.Ready() {
		if bus != nil {
			bus.Info("source", "源码已在本地："+spec.Dir)
		}
		return nil
	}

	// 用户手工 git clone 过来的目录：补个标记直接用，别浪费一次下载
	if adopt(spec) {
		if bus != nil {
			bus.Info("source", "发现本地已有源码，直接沿用："+spec.Dir)
		}
		return nil
	}

	url := spec.URL()
	if url == "" {
		return fmt.Errorf("仓库地址不合法：%s", spec.Repo)
	}

	var failures []string
	for _, mirror := range MirrorList() {
		target := mirror + url
		if bus != nil {
			bus.Info("source", "下载官方源码："+target)
		}
		if bus != nil {
			bus.Progress("source", "download", nil, "下载源码 "+spec.Repo)
		}
		if err := fetch(target, spec); err != nil {
			failures = append(failures, friendly(mirror, err))
			if bus != nil {
				bus.Warn("source", "这个源不行，换下一个："+friendly(mirror, err))
			}
			continue
		}
		if bus != nil {
			bus.Info("source", fmt.Sprintf("源码已就绪（%s）：%s", spec.Ref, spec.Dir))
		}
		return nil
	}
	return fmt.Errorf("下载官方源码失败：%s\n可以手工放：git clone %s %s", strings.Join(failures, "；"), spec.Repo, spec.Dir)
}

// adopt 判断目录里是否已经是一份完整源码（有 pyproject.toml），是的话补标记。
func adopt(spec Spec) bool {
	if spec.Dir == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(spec.Dir, "pyproject.toml")); err != nil {
		return false
	}
	return writeMarker(spec) == nil
}

// friendly 把镜像前缀拼进错误里，方便用户判断是网络还是源的问题。
func friendly(mirror string, err error) string {
	name := mirror
	if name == "" {
		name = "直连"
	}
	return name + ": " + err.Error()
}

// fetch 下载并解包一个 tarball 到 spec.Dir。
func fetch(url string, spec Spec) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "tts-manager/0.1")
	resp, err := Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := extract(resp.Body, spec); err != nil {
		return err
	}
	return writeMarker(spec)
}

// extract 解 tar.gz：去掉仓库名那一层目录，只接受常规文件/目录。
func extract(r io.Reader, spec Spec) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("不是 gzip：%w", err)
	}
	defer gz.Close()

	// 先解到临时目录，成功后再换上去：失败时不留半截目录
	tmp := spec.Dir + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	tr := tar.NewReader(gz)
	var written int64
	files := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("归档不完整：%w", err)
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if name == "." || name == "" {
			continue
		}
		// 去掉仓库名-版本/ 这一层
		if idx := strings.IndexByte(name, '/'); idx >= 0 {
			name = name[idx+1:]
		} else {
			continue // 顶层目录本身
		}
		if name == "" || strings.HasPrefix(name, "..") || path.IsAbs(name) {
			continue // 路径穿过上级目录：丢掉
		}
		target := filepath.Join(tmp, filepath.FromSlash(name))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			file, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
			if err != nil {
				return err
			}
			n, copyErr := io.Copy(file, io.LimitReader(tr, maxBytes))
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			written += n
			files++
			if written > maxBytes {
				return fmt.Errorf("解包超过 %d MiB，可能不是源码包", maxBytes>>20)
			}
		default:
			// 符号链接之类的一律忽略：源码包用不到，还能挡掉指到外面去的软链
			continue
		}
	}
	if files == 0 {
		return fmt.Errorf("归档里没有文件（下载可能被截断）")
	}
	if err := os.RemoveAll(spec.Dir); err != nil {
		return err
	}
	if err := os.Rename(tmp, spec.Dir); err != nil {
		return err
	}
	return nil
}

type Meta struct {
	Repo      string `json:"repo"`
	Ref       string `json:"ref"`
	FetchedAt string `json:"fetched_at"`
	Files     int    `json:"files"`
	Bytes     int64  `json:"bytes"`
}

func writeMarker(spec Spec) error {
	info := Meta{
		Repo:      spec.Repo,
		Ref:       spec.Ref,
		FetchedAt: time.Now().Format(time.RFC3339),
	}
	raw, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(spec.Dir, marker), append(raw, '\n'), 0o644)
}

// Info 读回完成标记（没有就返回 nil）。
func Info(dir string) *Meta {
	raw, err := os.ReadFile(filepath.Join(dir, marker))
	if err != nil {
		return nil
	}
	var info Meta
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil
	}
	return &info
}
