package models

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bluefrog/tts-manager/internal/paths"
)

const builtin = `
[[models]]
id = "stub"
name = "Kokoro"
engine = "stub"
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
	if len(got) != 2 || got[0] != "edge-tts" || got[1] != "stub" {
		t.Fatalf("SortedIDs = %v", got)
	}
	if sources := catalog.Sources(); len(sources) != 1 || sources[0] != "builtin" {
		t.Fatalf("Sources = %v", sources)
	}

	spec, ok := catalog.Get("stub")
	if !ok {
		t.Fatal("stub 不见了")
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
id = "stub"
name = "Stub 改名了"
engine = "stub"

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

	spec, _ := catalog.Get("stub")
	if spec.Name != "Stub 改名了" {
		t.Fatalf("同 id 应被覆盖，name = %q", spec.Name)
	}
	// 顺序仍按首次出现：内置的排前面，新增的追在后面
	got := catalog.All()
	if len(got) != 3 || got[0].ID != "stub" || got[1].ID != "edge-tts" || got[2].ID != "extra" {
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
engine = "stub"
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

func TestHomepageURL(t *testing.T) {
	cases := []struct{ homepage, repo, want string }{
		// 清单里写了就用写的（external 模型官方代码在 github，不在 HF）
		{"https://github.com/index-tts/index-tts", "IndexTeam/IndexTTS-2", "https://github.com/index-tts/index-tts"},
		// 没写就按 HF 仓库页拼
		{"", "coqui/XTTS-v2", "https://huggingface.co/coqui/XTTS-v2"},
		// 两样都没有（本地 coqui 权重、edge 这种在线服务）就没入口
		{"", "", ""},
		// 空白值当没写
		{"  ", "hexgrad/Kokoro-82M", "https://huggingface.co/hexgrad/Kokoro-82M"},
	}
	for _, c := range cases {
		if got := (ModelSpec{Homepage: c.homepage, Repo: c.repo}).HomepageURL(); got != c.want {
			t.Errorf("HomepageURL(homepage=%q, repo=%q) = %q, want %q", c.homepage, c.repo, got, c.want)
		}
	}
}

// TestLoadFillsHomepage 保证 /api/models 出去的每条记录都带着官网地址，
// 前端不用自己拼。
func TestLoadFillsHomepage(t *testing.T) {
	p := newPaths(t)
	catalog, err := Load(p, `
[[models]]
id = "repo-only"
name = "Repo Only"
engine = "breeze"
repo = "BreezeBlue/Breeze-TTS-2"

[[models]]
id = "with-home"
name = "With Home"
engine = "external"
repo = "IndexTeam/IndexTTS-2"
homepage = "https://github.com/index-tts/index-tts"

[[models]]
id = "no-link"
name = "No Link"
engine = "edge"
`)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := map[string]string{
		"repo-only": "https://huggingface.co/BreezeBlue/Breeze-TTS-2",
		"with-home": "https://github.com/index-tts/index-tts",
		"no-link":   "",
	}
	for id, wantURL := range want {
		spec, ok := catalog.Get(id)
		if !ok {
			t.Fatalf("%s 不见了", id)
		}
		if spec.Homepage != wantURL {
			t.Errorf("%s 的 Homepage = %q, want %q", id, spec.Homepage, wantURL)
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
id = "stub"
name = "Kokoro"
engine = "stub"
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
	if _, ok := linux.Get("stub"); !ok {
		t.Fatal("不限平台的模型不该被过滤掉")
	}
}

func TestSyncUserCopyWritesOnFirstRun(t *testing.T) {
	p := newPaths(t)
	if err := SyncUserCopy(p.ConfigFile(), builtin); err != nil {
		t.Fatalf("SyncUserCopy: %v", err)
	}
	raw, err := os.ReadFile(p.ConfigFile())
	if err != nil {
		t.Fatalf("副本应该被创建：%v", err)
	}
	// 打上摘要头，下次才知道这份没被改过
	firstLine, body, _ := strings.Cut(string(raw), "\n")
	if !strings.HasPrefix(firstLine, seedStamp) {
		t.Fatalf("第一行应该是摘要头：%q", firstLine)
	}
	if body != builtin {
		t.Fatalf("正文应该就是内置清单：\n%s", body)
	}
	if UserCopyLags(p.ConfigFile(), builtin) {
		t.Fatal("刚写的副本不该算落后")
	}
}

func TestSyncUserCopyFollowsUpgradeWhenUntouched(t *testing.T) {
	p := newPaths(t)
	if err := SyncUserCopy(p.ConfigFile(), builtin); err != nil {
		t.Fatalf("首次写副本：%v", err)
	}
	// 内置清单升级：没改过的副本要跟着换
	upgraded := builtin + "\n[[models]]\nid = \"new\"\nname = \"New\"\nengine = \"edge\"\n"
	if err := SyncUserCopy(p.ConfigFile(), upgraded); err != nil {
		t.Fatalf("升级副本：%v", err)
	}
	raw, _ := os.ReadFile(p.ConfigFile())
	if !strings.Contains(string(raw), `id = "new"`) {
		t.Fatalf("副本没跟上内置清单：\n%s", raw)
	}
}

func TestSyncUserCopyKeepsEditedCopy(t *testing.T) {
	p := newPaths(t)
	// 用户手改过（没有摘要头）：一个字都不能动
	edited := builtin + "\n# 我自己的备注\n"
	if err := os.MkdirAll(filepath.Dir(p.ConfigFile()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.ConfigFile(), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SyncUserCopy(p.ConfigFile(), builtin+"\n# 新版内置清单\n"); err != nil {
		t.Fatalf("SyncUserCopy: %v", err)
	}
	raw, _ := os.ReadFile(p.ConfigFile())
	if string(raw) != edited {
		t.Fatalf("手改过的副本被覆盖了：\n%s", raw)
	}
	// 但它确实落后于内置清单，得能被发现（日志里要提示用户）
	if !UserCopyLags(p.ConfigFile(), builtin+"\n# 新版内置清单\n") {
		t.Fatal("改过的旧副本应该报「落后」")
	}
}

func TestSyncUserCopyKeepsStampedButEditedBody(t *testing.T) {
	p := newPaths(t)
	if err := SyncUserCopy(p.ConfigFile(), builtin); err != nil {
		t.Fatal(err)
	}
	// 摘要头还在，但正文被改了：摘要对不上，不能覆盖
	raw, _ := os.ReadFile(p.ConfigFile())
	edited := string(raw) + "\n# 用户追加的一行\n"
	if err := os.WriteFile(p.ConfigFile(), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SyncUserCopy(p.ConfigFile(), builtin+"\n# 新版\n"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p.ConfigFile())
	if string(got) != edited {
		t.Fatalf("正文被改过的副本不该被覆盖：\n%s", got)
	}
}
