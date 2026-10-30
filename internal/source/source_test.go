package source

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bluefrog/tts-manager/internal/events"
)

// tarball 造一个 GitHub 风格的源码包：第一层是仓库目-版本/。
func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name string, body []byte, mode int64) {
		if err := tw.WriteHeader(&tar.Header{
			Name:     "index-tts-2.0.0/" + name,
			Mode:     mode,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("写 tar 头失败: %v", err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatalf("写 tar 内容失败: %v", err)
		}
	}
	for name, body := range files {
		add(name, []byte(body), 0o644)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("关闭 tar 失败: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("关闭 gzip 失败: %v", err)
	}
	return buf.Bytes()
}

func serve(t *testing.T, status int, body []byte) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(server.Close)
	return server
}

func specFor(t *testing.T, url, dir string) Spec {
	t.Helper()
	_ = url
	return Spec{
		Repo:   "https://github.com/index-tts/index-tts",
		Ref:    "v2.0.0",
		Dir:    dir,
		Needed: "indextts/infer_v2.py",
	}
}

func TestURLUsesTagsForVersionRef(t *testing.T) {
	spec := Spec{Repo: "https://github.com/index-tts/index-tts", Ref: "v2.0.0"}
	if got, want := spec.URL(), "https://github.com/index-tts/index-tts/archive/refs/tags/v2.0.0.tar.gz"; got != want {
		t.Fatalf("URL = %q, want %q", got, want)
	}
	spec.Ref = "main"
	if got := spec.URL(); !strings.Contains(got, "/refs/heads/main.tar.gz") {
		t.Fatalf("main 分支应该走 heads：%q", got)
	}
}

func TestEnsureExtractsAndMarks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index-tts")
	body := tarball(t, map[string]string{
		"pyproject.toml":            "[project]\nname = \"indextts\"\n",
		"indextts/infer_v2.py":      "# IndexTTS2\n",
		"indextts/BigVGAN/act.py":   "x = 1\n",
		"README.md":                 "hi\n",
		".github/workflows/ci.yaml": "on: push\n",
	})
	server := serve(t, http.StatusOK, body)
	t.Setenv("TTS_GH_MIRROR", server.URL+"/") // 镜像前缀 + 完整 URL 也指向这台服务器
	spec := specFor(t, server.URL, dir)

	bus := events.New(64)
	if err := Ensure(spec, bus); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	// 第一层仓库目录被剥掉了，文件直接落在 dir 下
	for _, name := range []string{"pyproject.toml", "indextts/infer_v2.py", "indextts/BigVGAN/act.py"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			t.Fatalf("%s 应该被解出来：%v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "index-tts-2.0.0")); err == nil {
		t.Fatal("不该保留仓库名前缀目录")
	}
	if !spec.Ready() {
		t.Fatal("写完 marker 之后 Ready() 应该是 true")
	}
	if meta := Info(dir); meta == nil || meta.Ref != "v2.0.0" {
		t.Fatalf("marker 内容不对：%+v", meta)
	}

	// 第二次调用不该再打网络（服务器已经关掉的镜像也拦不住它）
	if err := Ensure(spec, bus); err != nil {
		t.Fatalf("已就绪时 Ensure 应该直接返回：%v", err)
	}
}

func TestEnsureFallsBackToNextMirror(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index-tts")
	body := tarball(t, map[string]string{"indextts/infer_v2.py": "ok\n"})
	broken := serve(t, http.StatusForbidden, nil)
	good := serve(t, http.StatusOK, body)
	t.Setenv("TTS_GH_MIRROR", broken.URL+"/,"+good.URL+"/")
	spec := specFor(t, good.URL, dir)

	bus := events.New(64)
	if err := Ensure(spec, bus); err != nil {
		t.Fatalf("第一个源挂了应该换下一个：%v", err)
	}
	if !spec.Ready() {
		t.Fatal("换源成功后应该就绪")
	}

	// 第 403 那次的抱怨要留在日志里，用户才知道换过源
	found := false
	for _, ev := range bus.Recent(64) {
		if ev.Message != nil && strings.Contains(*ev.Message, "换下一个") {
			found = true
		}
	}
	if !found {
		t.Fatalf("换源应该有日志：%+v", bus.Recent(64))
	}
}

func TestEnsureRejectsTruncatedArchive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index-tts")
	body := tarball(t, map[string]string{"indextts/infer_v2.py": strings.Repeat("x", 4096)})
	truncated := body[:len(body)/2]
	server := serve(t, http.StatusOK, truncated)
	t.Setenv("TTS_GH_MIRROR", server.URL+"/")
	spec := specFor(t, server.URL, dir)

	err := Ensure(spec, events.New(8))
	if err == nil {
		t.Fatal("截断的包必须报错，不能留个假目录")
	}
	if !strings.Contains(err.Error(), "下载官方源码失败") {
		t.Fatalf("错误里要说清是下载失败：%v", err)
	}
	if _, statErr := os.Stat(dir); statErr == nil {
		t.Fatal("失败时不该留下源码目录")
	}
	if _, statErr := os.Stat(dir + ".tmp"); statErr == nil {
		t.Fatal("失败时不该留下临时目录")
	}
}

func TestExtractSkipsTraversalAndLinks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index-tts")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	write := func(hdr *tar.Header, body string) {
		hdr.Size = int64(len(body))
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("写头失败: %v", err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("写内容失败: %v", err)
		}
	}
	write(&tar.Header{Name: "repo-1.0/ok.txt", Mode: 0o644, Typeflag: tar.TypeReg}, "ok")
	write(&tar.Header{Name: "repo-1.0/../../evil.txt", Mode: 0o644, Typeflag: tar.TypeReg}, "evil")
	write(&tar.Header{Name: "repo-1.0/link", Linkname: "/etc/passwd", Mode: 0o644, Typeflag: tar.TypeSymlink}, "")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	spec := Spec{Repo: "https://github.com/x/y", Ref: "main", Dir: dir}
	if err := extract(&buf, spec); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ok.txt")); err != nil {
		t.Fatalf("正常文件应该解出来：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "link")); err == nil {
		t.Fatal("软链接不该被解开（指到外面去了）")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil.txt")); err == nil {
		t.Fatal("穿出目录的文件必须被丢掉")
	}
}

func TestEnsureWithoutRepoFails(t *testing.T) {
	err := Ensure(Spec{Dir: t.TempDir()}, nil)
	if err == nil || !strings.Contains(err.Error(), "源码仓库地址") {
		t.Fatalf("没有仓库地址要报错：%v", err)
	}
}

func TestReadyRequiresMarkerAndNeededFile(t *testing.T) {
	dir := t.TempDir()
	spec := Spec{Dir: dir, Needed: "indextts/infer_v2.py"}

	if err := os.MkdirAll(filepath.Join(dir, "indextts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "indextts", "infer_v2.py"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if spec.Ready() {
		t.Fatal("没有 marker 不算完整（可能是打断的半截目录）")
	}
	if err := writeMarker(spec); err != nil {
		t.Fatal(err)
	}
	if !spec.Ready() {
		t.Fatal("marker + 标志文件都在就算完整")
	}
	if err := os.Remove(filepath.Join(dir, "indextts", "infer_v2.py")); err != nil {
		t.Fatal(err)
	}
	if spec.Ready() {
		t.Fatal("标志文件没了就不算完整")
	}
}

// 保证 fetch 对非 200 的响应不留垃圾目录
func TestFetchHTTPError(t *testing.T) {
	server := serve(t, http.StatusNotFound, nil)
	dir := filepath.Join(t.TempDir(), "src")
	err := fetch(server.URL, Spec{Dir: dir})
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("应该报 HTTP 404：%v", err)
	}
	if _, statErr := os.Stat(dir); statErr == nil {
		t.Fatal("404 不该创建目录")
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		t.Fatalf("错误应该是 HTTP 状态而不是路径错误：%v", err)
	}
	_ = io.Discard
}
