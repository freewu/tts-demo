// Package history 维护生成记录：合成完成后在产物旁边写一份 sidecar JSON，
// 列表直接从产物目录扫出来 —— 这样换机器/换目录也不会丢历史。
package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bluefrog/tts-manager/internal/paths"
)

// audioExts 是算作「生成音频」的扩展名。
var audioExts = map[string]struct{}{"wav": {}, "mp3": {}, "flac": {}}

// Meta 是一条生成记录的元数据（sidecar 的内容，字段全可选：老文件可能没有）。
type Meta struct {
	Model      *string `json:"model"`
	Voice      *string `json:"voice"`
	Text       *string `json:"text"`
	SampleRate *uint32 `json:"sample_rate"`
	DurationMS *uint64 `json:"duration_ms"`
}

// Entry 是给 UI 的一条生成记录。
type Entry struct {
	// File 是文件名（不含目录，UI 用它做播放/删除的 key）。
	File      string `json:"file"`
	Path      string `json:"path"`
	AudioURL  string `json:"audio_url"`
	Bytes     uint64 `json:"bytes"`
	CreatedAt uint64 `json:"created_at"`
	Meta
}

// ErrInvalid 表示文件名不合法（空名 / 带路径分隔符 / 不是音频），对应 HTTP 400。
var ErrInvalid = errors.New("非法的文件名")

// Sidecar 返回产物对应的 sidecar 路径：`xxx.wav` → `xxx.wav.json`。
func Sidecar(audio string) string { return audio + ".json" }

func isAudio(path string) bool {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	_, ok := audioExts[ext]
	return ok
}

// Record 记一条生成历史（写 sidecar）。写失败不影响合成本身。
func Record(audio string, meta Meta) error {
	payload := map[string]any{
		"model":       meta.Model,
		"voice":       meta.Voice,
		"text":        meta.Text,
		"sample_rate": meta.SampleRate,
		"duration_ms": meta.DurationMS,
		"at":          time.Now().UnixMilli(),
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	file := Sidecar(audio)
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", file, err)
	}
	return nil
}

// List 列出产物目录里的生成记录，新的在前。limit<=0 表示不限。
func List(p *paths.Paths, limit int) []Entry {
	dir := p.OutDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []Entry{}
	}

	out := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if !isAudio(path) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		var meta Meta
		if raw, err := os.ReadFile(Sidecar(path)); err == nil {
			_ = json.Unmarshal(raw, &meta)
		}
		out = append(out, Entry{
			File:      entry.Name(),
			Path:      path,
			AudioURL:  "/audio/" + entry.Name(),
			Bytes:     uint64(info.Size()),
			CreatedAt: uint64(info.ModTime().UnixMilli()),
			Meta:      meta,
		})
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Remove 删掉一条生成记录（音频 + sidecar）。只能删产物目录里的东西。
func Remove(p *paths.Paths, file string) error {
	if file == "" || strings.ContainsAny(file, `/\`) || strings.Contains(file, "..") {
		return fmt.Errorf("%w：%s", ErrInvalid, file)
	}
	path := filepath.Join(p.OutDir(), file)
	if !isAudio(path) {
		return fmt.Errorf("%w：不是音频文件：%s", ErrInvalid, file)
	}
	if !p.IsInsideOutDir(path) {
		return fmt.Errorf("文件不在产物目录里：%s", file)
	}
	if _, err := os.Stat(path); err == nil {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("删除失败: %s: %w", path, err)
		}
	}
	if err := os.Remove(Sidecar(path)); err != nil && !os.IsNotExist(err) {
		_ = err
	}
	return nil
}
