package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 清单里的 IndexTTS 2 必须是「独立环境」形态：engine 不再是 external，
// venv/python/source 都写清楚。这几个字段是互斥逻辑的根，改坏了整轮都白做。
func TestIndexTTSSpecIsIsolated(t *testing.T) {
	c := newCore(t)
	spec, err := c.Spec("indextts-2")
	if err != nil {
		t.Fatalf("Spec(indextts-2): %v", err)
	}
	if spec.Engine == "external" {
		t.Fatal("IndexTTS 2 现在跑在自己的 venv 里，不该还是 external")
	}
	if !spec.Isolated() || spec.Venv != "indextts2" {
		t.Fatalf("venv = %q，want indextts2", spec.Venv)
	}
	if spec.Python != "3.11" {
		t.Fatalf("python = %q，want 3.11（官方要求 >=3.10,<3.12）", spec.Python)
	}
	if spec.Source == "" {
		t.Fatal("要跑官方仓库代码，source 不能空")
	}
	// 官方依赖（torch 2.8 / transformers 4.52）跟共享环境冲突，不能声明成共享 extras
	if len(spec.Extras) != 0 {
		t.Fatalf("专用环境不该再用共享 extras：%v", spec.Extras)
	}
}

func TestEnvGroupsCoverSharedAndIsolated(t *testing.T) {
	c := newCore(t)
	groups := c.EnvGroups()
	if len(groups) < 2 {
		t.Fatalf("至少要有「共享环境」+「IndexTTS 2 专用环境」两组：%+v", groups)
	}

	shared := groups[0]
	if shared.Name != "" || shared.Label != MainEnvLabel {
		t.Fatalf("第一组应该是共享环境：%+v", shared)
	}
	if !shared.Active {
		t.Fatal("默认激活的应该是共享环境")
	}
	if want := c.Paths.VenvDir(); shared.VenvDir != want {
		t.Fatalf("共享环境的 venv = %q，want %q", shared.VenvDir, want)
	}
	if len(shared.Models) == 0 {
		t.Fatal("共享环境应该列着用它的模型")
	}

	var isolated *EnvGroup
	for i := range groups {
		if groups[i].Name == "indextts2" {
			isolated = &groups[i]
		}
	}
	if isolated == nil {
		t.Fatalf("没找到 indextts2 组：%+v", groups)
	}
	if isolated.Label != "IndexTTS 2 专用环境" {
		t.Fatalf("Label = %q", isolated.Label)
	}
	if got, want := isolated.VenvDir, c.Paths.VenvDirFor("indextts2"); got != want {
		t.Fatalf("专用环境 venv = %q，want %q", got, want)
	}
	if !strings.Contains(isolated.VenvDir, filepath.Join("venvs", "indextts2")) {
		t.Fatalf("专用环境应该落在 venvs/<组名> 下：%q", isolated.VenvDir)
	}
	if isolated.Python != "3.11" {
		t.Fatalf("Python = %q，want 3.11", isolated.Python)
	}
	if len(isolated.Models) != 1 || isolated.Models[0] != "indextts-2" {
		t.Fatalf("Models = %v，want [indextts-2]", isolated.Models)
	}
	if isolated.Active {
		t.Fatal("没切过去之前不该是激活态")
	}
	if isolated.Note == "" {
		t.Fatal("应该有一句「为什么要单独一个环境」")
	}
}

// 核心诉求：激活 IndexTTS 2 时，共享环境里的模型全部不可用；切回来就恢复。
func TestActivateIsolatedGroupBlocksSharedModels(t *testing.T) {
	c := newCore(t)

	breeze, err := c.Spec("breeze-tts-2")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.blockedByVenv(breeze); err != nil {
		t.Fatalf("共享环境激活时 breeze 不该被拦：%v", err)
	}

	if err := c.SetActiveEnvGroup("indextts2"); err != nil {
		t.Fatalf("切到 indextts2 失败：%v", err)
	}
	if got := c.ActiveEnvGroup(); got != "indextts2" {
		t.Fatalf("ActiveEnvGroup = %q", got)
	}

	err = c.blockedByVenv(breeze)
	if err == nil {
		t.Fatal("激活 IndexTTS 2 之后，共享环境的模型必须不可用")
	}
	for _, want := range []string{"IndexTTS 2 专用环境", MainEnvLabel} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("拦截文案要说清两边是什么环境（缺 %q）：%v", want, err)
		}
	}

	// 它自己的模型当然能用
	spec, _ := c.Spec("indextts-2")
	if err := c.blockedByVenv(spec); err != nil {
		t.Fatalf("indextts-2 自己不该被拦：%v", err)
	}

	// checkUsable 走的是同一条判断，别只拦列表不拦接口
	if err := c.checkUsable(breeze); err == nil {
		t.Fatal("checkUsable 也要拦住共享环境的模型")
	}

	// 模型列表上要能看到原因
	blocked := map[string]ModelInfo{}
	for _, info := range c.Models(false) {
		blocked[info.ID] = info
	}
	if got := blocked["breeze-tts-2"]; got.Usable {
		t.Fatal("列表里 breeze 应该是不可用")
	} else if !strings.Contains(got.BlockedReason, "专用环境") {
		t.Fatalf("BlockedReason 要说明原因：%q", got.BlockedReason)
	}

	// 切回共享环境 → 恢复
	if err := c.SetActiveEnvGroup(""); err != nil {
		t.Fatalf("切回共享环境失败：%v", err)
	}
	if err := c.blockedByVenv(breeze); err != nil {
		t.Fatalf("切回来之后 breeze 应该能用：%v", err)
	}
}

func TestActiveGroupPersistsAcrossRestart(t *testing.T) {
	t.Setenv("TTS_NO_PREWARM", "1")
	root := t.TempDir()
	first, err := InitWith(&root)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.SetActiveEnvGroup("indextts2"); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(root, "config", "env.toml"))
	if err != nil {
		t.Fatalf("激活状态应该落盘：%v", err)
	}
	if !strings.Contains(string(raw), `active = "indextts2"`) {
		t.Fatalf("env.toml 内容不对：\n%s", raw)
	}

	second, err := InitWith(&root)
	if err != nil {
		t.Fatal(err)
	}
	if got := second.ActiveEnvGroup(); got != "indextts2" {
		t.Fatalf("重启后应该还记得激活的组，got %q", got)
	}
	breeze, _ := second.Spec("breeze-tts-2")
	if err := second.blockedByVenv(breeze); err == nil {
		t.Fatal("重启后互斥仍然要生效")
	}
}

func TestActivateUnknownGroupRejected(t *testing.T) {
	c := newCore(t)
	err := c.SetActiveEnvGroup("nope")
	if err == nil {
		t.Fatal("清单里没有的组要报错")
	}
	if !strings.Contains(err.Error(), "nope") {
		t.Fatalf("错误里要带上组名：%v", err)
	}
	if got := c.ActiveEnvGroup(); got != "" {
		t.Fatalf("失败时不该改激活状态，got %q", got)
	}
}

// 用户删掉模型（清单里没这个组了）之后，env.toml 里的旧值要能自愈。
func TestStaleActiveGroupFallsBackToShared(t *testing.T) {
	c := newCore(t)
	file := c.Paths.EnvSettingsFile()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("active = \"ghost\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := c.loadActiveGroup(); got != "" {
		t.Fatalf("清单里没有的组应该退回共享环境，got %q", got)
	}
}

func TestSourceDirResolvesRelativeToRoot(t *testing.T) {
	c := newCore(t)
	spec, err := c.Spec("indextts-2")
	if err != nil {
		t.Fatal(err)
	}
	got := c.sourceDir(spec)
	if !filepath.IsAbs(got) {
		t.Fatalf("源码目录应该是绝对路径：%q", got)
	}
	if want := filepath.Join(c.Paths.Root, "runtime", "index-tts"); got != want {
		t.Fatalf("sourceDir = %q，want %q", got, want)
	}

	// 绝对路径原样用（用户想放哪就放哪）
	spec.Source = filepath.Join(t.TempDir(), "idx")
	if got := c.sourceDir(spec); got != spec.Source {
		t.Fatalf("绝对路径不该被拼接：%q", got)
	}
	spec.Source = ""
	if got := c.sourceDir(spec); got != "" {
		t.Fatalf("没有 source 的模型要返回空：%q", got)
	}
}

func TestEnsureSourceUsesConfiguredRepo(t *testing.T) {
	c := newCore(t)
	spec, err := c.Spec("indextts-2")
	if err != nil {
		t.Fatal(err)
	}
	dir := c.sourceDir(spec)

	// 目录里已经有代码（用户手工 clone 的）→ 不联网也能过
	if err := os.MkdirAll(filepath.Join(dir, "indextts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte("[project]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 任何网络请求都说明它没认出本地已有的源码（这里故意指向一个不存在的端口）
	t.Setenv("TTS_GH_MIRROR", "http://127.0.0.1:1/")
	if err := c.ensureSource(spec); err != nil {
		t.Fatalf("手工放好的源码应该直接认：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".tts-source.json")); err != nil {
		t.Fatalf("沿用手工源码时应该补上完成标记：%v", err)
	}

	// 没有 source 的模型（比如 edge-tts）不该被这事拦住
	edge, err := c.Spec("edge-tts")
	if err != nil {
		t.Skip("清单里没有 edge-tts")
	}
	if err := c.ensureSource(edge); err != nil {
		t.Fatalf("不需要源码的模型应该直接过：%v", err)
	}
}
