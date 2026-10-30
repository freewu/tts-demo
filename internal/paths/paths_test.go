package paths

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newPaths(t *testing.T) *Paths {
	t.Helper()
	p, err := WithRoot(t.TempDir())
	if err != nil {
		t.Fatalf("WithRoot: %v", err)
	}
	return p
}

func TestWithRootCreatesLayout(t *testing.T) {
	p := newPaths(t)
	for _, dir := range []string{
		p.Root,
		p.RuntimeDir(),
		p.PythonDir(),
		p.PythonsDir(),
		p.VenvDir(),
		p.ModelsDir(),
		p.OutDir(),
		p.LogsDir(),
		filepath.Join(p.Root, "config"),
	} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Fatalf("目录没建出来：%s (%v)", dir, err)
		}
	}
	// 默认布局 = 没有覆盖
	if !p.Layout().Empty() {
		t.Fatalf("默认布局应该是空的：%+v", p.Layout())
	}
	if p.ModelsDir() != p.DefaultModelsDir() || p.OutDir() != p.DefaultOutDir() {
		t.Fatalf("默认目录不对：%s / %s", p.ModelsDir(), p.OutDir())
	}
}

func TestResolveHonoursTTSHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TTS_HOME", root)
	p, err := Resolve()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if filepath.Clean(p.Root) != filepath.Clean(root) {
		t.Fatalf("TTS_HOME 没生效：%s != %s", p.Root, root)
	}
}

func TestSetLayoutPersistsAndApplies(t *testing.T) {
	p := newPaths(t)
	models := filepath.Join(t.TempDir(), "weights")
	out := filepath.Join(t.TempDir(), "audio")

	layout, err := p.SetLayout(Layout{ModelsDir: &models, OutDir: &out})
	if err != nil {
		t.Fatalf("SetLayout: %v", err)
	}
	if layout.ModelsDir == nil || *layout.ModelsDir != models {
		t.Fatalf("返回值不对：%+v", layout)
	}
	if p.ModelsDir() != models || p.OutDir() != out {
		t.Fatalf("热改没生效：%s / %s", p.ModelsDir(), p.OutDir())
	}
	// 换了权重目录，HF_HOME 跟着走
	if p.HFHome() != filepath.Join(models, "hub") {
		t.Fatalf("HFHome 没跟着改：%s", p.HFHome())
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("新产物目录应被创建：%v", err)
	}

	raw, err := os.ReadFile(p.LayoutFile())
	if err != nil {
		t.Fatalf("layout.json 没写出来：%v", err)
	}
	var stored Layout
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("layout.json 解析失败：%v", err)
	}
	if stored.OutDir == nil || *stored.OutDir != out {
		t.Fatalf("落盘内容不对：%s", raw)
	}

	// 重新加载同根目录，覆盖配置应该还在
	reopened, err := WithRoot(p.Root)
	if err != nil {
		t.Fatalf("WithRoot: %v", err)
	}
	if reopened.OutDir() != out {
		t.Fatalf("重启后覆盖配置丢了：%s", reopened.OutDir())
	}
}

func TestSetLayoutRejectsRelativePath(t *testing.T) {
	p := newPaths(t)
	rel := "relative/weights"
	if _, err := p.SetLayout(Layout{ModelsDir: &rel}); err == nil {
		t.Fatal("相对路径应该被拒绝")
	}
	if p.ModelsDir() != p.DefaultModelsDir() {
		t.Fatal("失败时不该改动内存里的布局")
	}
}

func TestSetLayoutEmptyStringRestoresDefault(t *testing.T) {
	p := newPaths(t)
	models := t.TempDir()
	if _, err := p.SetLayout(Layout{ModelsDir: &models}); err != nil {
		t.Fatalf("SetLayout: %v", err)
	}
	blank := "  "
	layout, err := p.SetLayout(Layout{ModelsDir: &blank})
	if err != nil {
		t.Fatalf("SetLayout: %v", err)
	}
	if !layout.Empty() {
		t.Fatalf("空字符串应视为「恢复默认」：%+v", layout)
	}
	if p.ModelsDir() != p.DefaultModelsDir() {
		t.Fatalf("没恢复默认：%s", p.ModelsDir())
	}
}

func TestNormalizedTrimsWhitespace(t *testing.T) {
	models := "  /tmp/weights  "
	layout := Layout{ModelsDir: &models}.Normalized()
	if layout.ModelsDir == nil || *layout.ModelsDir != models {
		t.Fatalf("路径内容不应该被裁剪，只把全空白当成未设置：%+v", layout)
	}
	if !(Layout{ModelsDir: new(string)}).Normalized().Empty() {
		t.Fatal("空串应归一成 nil")
	}
}

func TestNewOutputPath(t *testing.T) {
	p := newPaths(t)
	first := p.NewOutputPath("kokoro-82m")
	second := p.NewOutputPath("kokoro-82m")

	if filepath.Ext(first) != ".wav" || !strings.HasPrefix(filepath.Base(first), "kokoro-82m-") {
		t.Fatalf("产物名不像样：%s", first)
	}
	if filepath.Dir(first) != p.OutDir() {
		t.Fatalf("产物应落在产物目录：%s", first)
	}
	if first == second {
		t.Fatal("两次生成的产物名应该不同")
	}
	if !p.IsInsideOutDir(first) {
		t.Fatalf("IsInsideOutDir 判错了：%s", first)
	}
}

func TestIsInsideOutDir(t *testing.T) {
	p := newPaths(t)
	out := p.OutDir()

	if !p.IsInsideOutDir(out) {
		t.Fatal("产物目录本身应该算「在里面」")
	}
	if !p.IsInsideOutDir(filepath.Join(out, "sub", "a.wav")) {
		t.Fatal("子路径应该算「在里面」")
	}
	if p.IsInsideOutDir(filepath.Join(out, "..", "escape.wav")) {
		t.Fatal("`..` 逃出去的路径不该算在里面")
	}
	if p.IsInsideOutDir(filepath.Join(t.TempDir(), "a.wav")) {
		t.Fatal("别的目录不该算在里面")
	}
}

func TestDescribeOrderIsStable(t *testing.T) {
	p := newPaths(t)
	got := p.Describe()
	want := []string{"root", "python", "venv", "pythons", "models", "output", "voices"}
	if len(got) != len(want) {
		t.Fatalf("Describe 条目数 = %d", len(got))
	}
	for idx, key := range want {
		if got[idx][0] != key {
			t.Fatalf("Describe[%d] = %s, want %s", idx, got[idx][0], key)
		}
	}
}
