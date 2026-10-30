package core

// 记住「上次启用了哪些模型」（`$TTS_HOME/config/state.toml`）。
//
// 为什么要记：`c.active` 以前只在内存里，重启后全部回到「未启用」，用户每次都得
// 把自己常用的那几个模型重新点一遍「启用」。而「启用」本质上是用户意图，不是磁盘
// 事实 —— 权重下完没下完由 `models/state/<id>/ready.json` 管，这里只记意图。
//
// 恢复时不拉起 worker：模型（XTTS 1.9 GB、breeze 几十 GB）不该在启动时就占内存/显存，
// 合成路径本来就有一条「没加载就先 Activate」的兜底，第一次合成时再加载。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// persistedState 是 `config/state.toml` 的内容。
type persistedState struct {
	// Enabled 是启用过的模型 id（按启用顺序）。
	Enabled []string `toml:"enabled"`
}

// loadEnabled 从 `config/state.toml` 读回上次启用的模型。
//
// 清单里已经没有的 id 直接丢掉（用户删了模型 / 换了清单），坏文件按「没记录」处理：
// 这只是个便利功能，不能因为它挡住启动。
func (c *Core) loadEnabled() {
	file := c.Paths.StateFile()
	raw, err := os.ReadFile(file)
	if err != nil {
		return
	}
	var state persistedState
	if _, err := toml.Decode(string(raw), &state); err != nil {
		c.Events.Warn("core", "读 "+file+" 失败，按「没有启用记录」处理："+err.Error())
		return
	}

	enabled := make([]string, 0, len(state.Enabled))
	for _, id := range state.Enabled {
		id = strings.TrimSpace(id)
		if id == "" || contains(enabled, id) {
			continue
		}
		if _, err := c.Spec(id); err != nil {
			c.Events.Warn("core", "上次启用的模型 "+id+" 已经不在清单里了，忽略")
			continue
		}
		enabled = append(enabled, id)
	}
	if len(enabled) == 0 {
		return
	}

	message := "已启用（第一次合成时会自动加载）"
	c.mu.Lock()
	c.active = enabled
	for _, id := range enabled {
		entry := newRuntime()
		entry.Message = &message
		c.runtime[id] = &entry
	}
	c.mu.Unlock()

	c.Events.Info("core", fmt.Sprintf("恢复上次启用的 %d 个模型：%s（合成时才加载）",
		len(enabled), strings.Join(enabled, " / ")))
}

// persistEnabled 把当前启用的模型列表落盘。
//
// 写不进去只警告：状态丢了不影响合成，只是下次要重新点一次「启用」。
func (c *Core) persistEnabled() {
	ids := c.ActiveModels()
	file := c.Paths.StateFile()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		c.Events.Warn("core", "启用状态保存失败（不影响使用）："+err.Error())
		return
	}

	var body strings.Builder
	body.WriteString("# 上次启用的模型（重启后自动恢复；真正加载进内存是在第一次合成时）\n")
	body.WriteString("enabled = [")
	for i, id := range ids {
		if i > 0 {
			body.WriteString(", ")
		}
		body.WriteString(fmt.Sprintf("%q", id))
	}
	body.WriteString("]\n")

	if err := os.WriteFile(file, []byte(body.String()), 0o644); err != nil {
		c.Events.Warn("core", "启用状态保存失败（不影响使用）："+err.Error())
	}
}
