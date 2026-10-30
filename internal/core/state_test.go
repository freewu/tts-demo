package core

// 「上次启用了哪些模型」要记住：重启后不该让用户把常用模型重新点一遍「启用」。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// enableInMemory 直接改内存里的启用列表，绕开 Activate（那要真的拉起 worker）。
func enableInMemory(c *Core, ids ...string) {
	c.mu.Lock()
	c.active = append([]string{}, ids...)
	c.mu.Unlock()
}

func TestEnabledModelsPersistAcrossRestart(t *testing.T) {
	t.Setenv("TTS_NO_PREWARM", "1")
	t.Setenv("HF_ENDPOINT", "https://hf-mirror.example")
	root := t.TempDir()
	first, err := InitWith(&root)
	if err != nil {
		t.Fatal(err)
	}
	enableInMemory(first, "kokoro-82m", "chattts")
	first.persistEnabled()

	raw, err := os.ReadFile(filepath.Join(root, "config", "state.toml"))
	if err != nil {
		t.Fatalf("启用状态应该落盘到 config/state.toml：%v", err)
	}
	for _, id := range []string{"kokoro-82m", "chattts"} {
		if !strings.Contains(string(raw), `"`+id+`"`) {
			t.Fatalf("state.toml 里应该有 %s：\n%s", id, raw)
		}
	}

	second, err := InitWith(&root)
	if err != nil {
		t.Fatal(err)
	}
	got := second.ActiveModels()
	if len(got) != 2 || got[0] != "kokoro-82m" || got[1] != "chattts" {
		t.Fatalf("重启后应该按原顺序记住启用的模型，got %v", got)
	}
	if !second.IsActive("chattts") {
		t.Fatal("重启后 IsActive 也要认得")
	}
	runtime := second.StateOf("kokoro-82m")
	if runtime.State != "idle" {
		t.Fatalf("恢复出来的模型是「已启用但没加载」，状态应该是 idle，got %q", runtime.State)
	}
	if runtime.Message == nil || !strings.Contains(*runtime.Message, "自动加载") {
		t.Fatalf("恢复出来的模型要说明「合成时才加载」，got %v", runtime.Message)
	}
	// 关键：恢复不能顺手把模型加载进内存（XTTS 1.9 GB、几十 GB 的模型更不行）
	second.mu.Lock()
	workers := len(second.workers)
	second.mu.Unlock()
	if workers != 0 {
		t.Fatalf("启动时不该拉起 worker，got %d 个", workers)
	}
}

func TestEnabledModelsSkipIdsGoneFromCatalog(t *testing.T) {
	c := newCore(t)
	file := c.Paths.StateFile()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "enabled = [\"kokoro-82m\", \"已经删掉的模型\", \"kokoro-82m\"]\n"
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	c.loadEnabled()
	got := c.ActiveModels()
	if len(got) != 1 || got[0] != "kokoro-82m" {
		t.Fatalf("清单里没有的 id 要丢掉、重复的要合并，got %v", got)
	}
}

func TestBrokenStateFileIgnored(t *testing.T) {
	c := newCore(t)
	file := c.Paths.StateFile()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("enabled = [哦豁\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	c.loadEnabled()
	if got := c.ActiveModels(); len(got) != 0 {
		t.Fatalf("坏文件按「没有启用记录」处理，got %v", got)
	}
}

func TestDeactivateAllKeepsEnabledList(t *testing.T) {
	c := newCore(t)
	enableInMemory(c, "kokoro-82m")
	c.persistEnabled()

	// 切环境组 / 重建 venv 走的是 DeactivateAll：worker 要停，但用户的启用意图不变
	c.DeactivateAll()
	if got := c.ActiveModels(); len(got) != 1 || got[0] != "kokoro-82m" {
		t.Fatalf("DeactivateAll 不该清掉启用列表，got %v", got)
	}
	raw, err := os.ReadFile(c.Paths.StateFile())
	if err != nil {
		t.Fatalf("读 state.toml 失败：%v", err)
	}
	if !strings.Contains(string(raw), `"kokoro-82m"`) {
		t.Fatalf("DeactivateAll 不该改盘上的记录：\n%s", raw)
	}

	// 「全部禁用」才是真的清空
	c.DisableAll()
	if got := c.ActiveModels(); len(got) != 0 {
		t.Fatalf("DisableAll 之后不该还有启用的模型，got %v", got)
	}
	raw, err = os.ReadFile(c.Paths.StateFile())
	if err != nil {
		t.Fatalf("读 state.toml 失败：%v", err)
	}
	if strings.Contains(string(raw), `"kokoro-82m"`) {
		t.Fatalf("DisableAll 之后盘上也要清掉：\n%s", raw)
	}
}

func TestDeactivatePersists(t *testing.T) {
	c := newCore(t)
	enableInMemory(c, "kokoro-82m", "chattts")
	c.persistEnabled()

	if err := c.Deactivate("kokoro-82m"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(c.Paths.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"kokoro-82m"`) {
		t.Fatalf("禁用之后盘上不该还有它：\n%s", raw)
	}
	if !strings.Contains(string(raw), `"chattts"`) {
		t.Fatalf("别的模型不能被顺手清掉：\n%s", raw)
	}
}
