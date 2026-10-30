package models

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bluefrog/tts-manager/internal/paths"
)

const builtin = `
[[models]]
id = "mock"
name = "Mock"
engine = "mock"
description = "内置自测"

[[models]]
id = "edge-tts"
name = "Edge TTS"
engine = "edge"
`

func newPaths(t *testing.T) *paths.Paths {
	t.Helper()
	root := t.TempDir()
	p, err := paths.WithRoot(root)
	if err != nil {
		t.Fatalf("WithRoot: %v", err)
	}
	return p
}

func TestLoadBuiltinOnly(t *testing.T) {
	p := newPaths(t)
	catalog, err := Load(p, builtin)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	got := catalog.SortedIDs()
	if len(got) != 2 || got[0] != "edge-tts" || got[1] != "mock" {
		t.Fatalf("SortedIDs = %v", got)
	}
	if sources := catalog.Sources(); len(sources) != 1 || sources[0] != "builtin" {
		t.Fatalf("Sources = %v", sources)
	}

	spec, ok := catalog.Get("mock")
	if !ok {
		t.Fatal("mock 不见了")
	}
	// 空集合要归一成空切片，前端拿到的永远是数组
	if spec.Voices == nil || spec.Extras == nil || spec.Tags == nil || spec.Languages == nil {
		t.Fatalf("切片字段应归一成空切片：%+v", spec)
	}
}

func TestLoadOverridesSameIDAndKeepsOrder(t *testing.T) {
	p := newPaths(t)
	override := `
[[models]]
id = "mock"
name = "Mock 改名了"
engine = "mock"

[[models]]
id = "extra"
name = "Extra"
engine = "edge"
`
	if err := os.WriteFile(p.ConfigFile(), []byte(override), 0o644); err != nil {
		t.Fatalf("写用户清单: %v", err)
	}

	catalog, err := Load(p, builtin)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	spec, _ := catalog.Get("mock")
	if spec.Name != "Mock 改名了" {
		t.Fatalf("同 id 应被覆盖，name = %q", spec.Name)
	}
	// 顺序仍按首次出现：内置的排前面，新增的追在后面
	got := catalog.All()
	if len(got) != 3 || got[0].ID != "mock" || got[1].ID != "edge-tts" || got[2].ID != "extra" {
		t.Fatalf("合并顺序不对：%v", catalog.All())
	}
	if sources := catalog.Sources(); len(sources) != 2 || sources[0] != "builtin" || sources[1] != p.ConfigFile() {
		t.Fatalf("Sources = %v", sources)
	}
}

func TestLoadRejectsEmptyCatalog(t *testing.T) {
	p := newPaths(t)
	if _, err := Load(p, ""); err == nil {
		t.Fatal("空清单应该报错")
	}
}

func TestLoadRejectsBadTOML(t *testing.T) {
	p := newPaths(t)
	if _, err := Load(p, "[[models]\nid = "); err == nil {
		t.Fatal("非法 TOML 应该报错")
	}
}

func TestLoadSkipsBlankID(t *testing.T) {
	p := newPaths(t)
	catalog, err := Load(p, builtin+`
[[models]]
name = "没有 id"
engine = "mock"
`)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(catalog.All()) != 2 {
		t.Fatalf("没有 id 的条目应该被跳过：%v", catalog.All())
	}
}

func TestRepoCacheDir(t *testing.T) {
	cases := map[string]string{
		"BreezeBlue/Breeze-TTS-2": "models--BreezeBlue--Breeze-TTS-2",
		"coqui/XTTS-v2":           "models--coqui--XTTS-v2",
		"":                        "",
		"only-owner":              "",
		"/name":                   "",
	}
	for repo, want := range cases {
		if got := (ModelSpec{Repo: repo}).RepoCacheDir(); got != want {
			t.Errorf("RepoCacheDir(%q) = %q, want %q", repo, got, want)
		}
	}
}

func TestOptionsJSONNeverNil(t *testing.T) {
	if got := (ModelSpec{}).OptionsJSON(); got == nil || len(got) != 0 {
		t.Fatalf("OptionsJSON 不该返回 nil：%v", got)
	}
	opt := map[string]any{"device": "cpu"}
	if got := (ModelSpec{Options: opt}).OptionsJSON(); got["device"] != "cpu" {
		t.Fatalf("OptionsJSON 丢了值：%v", got)
	}
}

func TestDevConfigFileFindsRepoCatalog(t *testing.T) {
	// 测试的工作目录是包目录，里面没有 config/models.toml
	if file := newPaths(t).DevConfigFile(); file != "" {
		t.Fatalf("包目录里不该有开发态清单：%s", file)
	}

	root := t.TempDir()
	p, err := paths.WithRoot(root)
	if err != nil {
		t.Fatalf("WithRoot: %v", err)
	}
	file := filepath.Join(root, "config", "models.toml")
	if err := os.WriteFile(file, []byte(builtin), 0o644); err != nil {
		t.Fatalf("写清单: %v", err)
	}
	old, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	if got := p.DevConfigFile(); got != file {
		t.Fatalf("DevConfigFile = %q, want %q", got, file)
	}
}

func TestPlatformAllowed(t *testing.T) {
	cases := []struct {
		platforms []string
		goos      string
		want      bool
	}{
		{nil, "windows", true},
		{[]string{}, "linux", true},
		{[]string{"windows"}, "windows", true},
		{[]string{"windows"}, "linux", false},
		{[]string{"Windows"}, "windows", true}, // 大小写不敏感
		{[]string{"linux", "darwin"}, "darwin", true},
		{[]string{"linux", "darwin"}, "windows", false},
	}
	for _, c := range cases {
		old := Platform
		Platform = c.goos
		got := PlatformAllowed(ModelSpec{Platforms: c.platforms})
		Platform = old
		if got != c.want {
			t.Errorf("PlatformAllowed(%v) on %s = %v，想要 %v", c.platforms, c.goos, got, c.want)
		}
	}
}

// edge-tts 只该在 Windows 上出现：别的平台直接不加载，前端拿不到这条。
func TestLoadFiltersByPlatform(t *testing.T) {
	old := Platform
	defer func() { Platform = old }()

	catalog := `
[[models]]
id = "edge-tts"
name = "Edge TTS"
engine = "edge"
platforms = ["windows"]

[[models]]
id = "mock"
name = "Mock"
engine = "mock"
`
	p := newPaths(t)
	Platform = "windows"
	win, err := Load(p, catalog)
	if err != nil {
		t.Fatalf("Load(windows): %v", err)
	}
	if _, ok := win.Get("edge-tts"); !ok {
		t.Fatal("Windows 上应该有 edge-tts")
	}

	Platform = "linux"
	linux, err := Load(p, catalog)
	if err != nil {
		t.Fatalf("Load(linux): %v", err)
	}
	if _, ok := linux.Get("edge-tts"); ok {
		t.Fatal("非 Windows 上不该有 edge-tts")
	}
	if _, ok := linux.Get("mock"); !ok {
		t.Fatal("不限平台的模型不该被过滤掉")
	}
}
