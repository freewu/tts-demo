package core

// 环境组：依赖互相打架的模型各占一个独立 venv。
//
// 共享主环境在 `$TTS_HOME/venv`，专用环境在 `$TTS_HOME/venvs/<组名>`。
// 为什么需要：IndexTTS 2 的官方仓库钉死 `python <3.12` / `torch==2.8.*` /
// `transformers==4.52.1`，装进共享 venv 会把 breeze（torch 2.9.1、
// transformers 4.57.3）和 coqui 一起顶掉 —— 装好一个就坏另一个。
//
// 规则（和用户确认过的口头约定一致）：
//
//  1. 同一时间只有一组「激活」：激活 IndexTTS 2 时，共享环境里那些模型一律
//     按不可用处理（`blocked_reason` 会说清怎么切回去）；
//  2. 激活只是换指针 + 建 venv，两边的 venv 都留在磁盘上，切回来不用重装；
//  3. 装依赖 / 下载权重 / 合成只允许在「激活组 == 模型所属组」时进行，
//     免得用户对着按不动的按钮猜。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"github.com/bluefrog/tts-manager/internal/models"
	"github.com/bluefrog/tts-manager/internal/pyenv"
	"github.com/bluefrog/tts-manager/internal/source"
)

// MainEnvLabel 是共享主环境在界面上的名字。
const MainEnvLabel = "共享环境"

// EnvGroup 是一个环境组的概况（「Python 环境」页的切换器用它）。
type EnvGroup struct {
	// Name 是组名（空字符串 = 共享主环境），也是激活时传的值。
	Name string `json:"name"`
	// Label 是展示名：共享环境 / IndexTTS 2 专用环境。
	Label string `json:"label"`
	// VenvDir 是这个组的 venv 目录。
	VenvDir string `json:"venv_dir"`
	// Python 是这组要求的解释器版本（`3.11`，空 = 用当前选中的）。
	Python string `json:"python"`
	// Models 是属于这组的模型 id。
	Models []string `json:"models"`
	// Active 表示这是当前激活的组。
	Active bool `json:"active"`
	// Created 表示 venv 目录已经有了（没激活的组只看这个，不去探测依赖）。
	Created bool `json:"created"`
	// Note 是「为什么它单独一个环境」的人话说明。
	Note string `json:"note,omitempty"`
	// Problem 是这一组现在缺什么（没有 python 3.11 / venv 还没建），空 = 没事。
	Problem string `json:"problem,omitempty"`
}

// EnvReport 是 `/api/env`、`/api/python` 返回的环境全貌。
type EnvReport struct {
	pyenv.EnvStatus
	// Active 是当前激活的组名（空 = 共享主环境）。
	Active string `json:"active_group"`
	// Groups 是所有环境组（含共享主环境），顺序稳定。
	Groups []EnvGroup `json:"groups"`
}

// envSettings 是 `config/env.toml` 的内容。
type envSettings struct {
	Active string `toml:"active"`
}

// ActiveEnvGroup 返回当前激活的组名（空 = 共享主环境）。
func (c *Core) ActiveEnvGroup() string {
	c.envMu.Lock()
	defer c.envMu.Unlock()
	return c.activeGroup
}

// envFor 返回某个环境组的句柄（惰性创建，按组缓存）。
//
// 空组直接返回主环境句柄 c.Env：启动时建好的那个，测试里也一直用它。
func (c *Core) envFor(group string) *pyenv.Env {
	group = strings.TrimSpace(group)
	if group == "" {
		return c.Env
	}
	c.envMu.Lock()
	defer c.envMu.Unlock()
	if e, ok := c.envs[group]; ok {
		e.SetBase(c.resolveBaseLocked(group))
		return e
	}
	e := pyenv.New(c.Env.PythonDir(), c.Paths.VenvDirFor(group))
	e.SetBase(c.resolveBaseLocked(group))
	c.envs[group] = e
	return e
}

// resolveBaseLocked 挑这一组该用哪个基础解释器（调用方持有 envMu，或初始化阶段）。
func (c *Core) resolveBaseLocked(group string) *string {
	want := c.groupPython(group)
	if want == "" {
		return c.Pythons.Selected()
	}
	// 已经建好的 venv 就按当初记录的解释器走，别每次重算（换了会让 venv 失效）
	if venv := c.Paths.VenvDirFor(group); venv != "" {
		env := pyenv.New(c.Env.PythonDir(), venv)
		if base := env.VenvBase(); base != nil && *base != "auto" {
			return base
		}
	}
	for _, item := range c.Pythons.Report(false).Interpreters {
		if !item.Usable || !strings.HasPrefix(item.Version, want) {
			continue
		}
		path := item.Path
		return &path
	}
	return c.Pythons.Selected()
}

// groupPython 返回这一组要求的 python 版本（多模型同组时取第一个非空的）。
func (c *Core) groupPython(group string) string {
	group = strings.TrimSpace(group)
	for _, spec := range c.Catalog.All() {
		if strings.TrimSpace(spec.Venv) != group {
			continue
		}
		if v := strings.TrimSpace(spec.Python); v != "" {
			return v
		}
	}
	return ""
}

// groupLabel 给组起个展示名：取该组第一个模型的名字 +「专用环境」。
func (c *Core) groupLabel(group string) string {
	group = strings.TrimSpace(group)
	if group == "" {
		return MainEnvLabel
	}
	for _, spec := range c.Catalog.All() {
		if strings.TrimSpace(spec.Venv) == group {
			return spec.Name + " 专用环境"
		}
	}
	return group + " 专用环境"
}

// EnvGroups 汇总所有环境组（顺序：共享主环境在最前，其余按出现顺序）。
func (c *Core) EnvGroups() []EnvGroup {
	active := c.ActiveEnvGroup()
	byName := map[string]*EnvGroup{}
	order := []string{""}
	byName[""] = &EnvGroup{Name: "", Label: MainEnvLabel}

	for _, spec := range c.Catalog.All() {
		group := strings.TrimSpace(spec.Venv)
		if group == "" {
			group = ""
		}
		g, ok := byName[group]
		if !ok {
			g = &EnvGroup{Name: group, Label: c.groupLabel(group)}
			byName[group] = g
			order = append(order, group)
		}
		g.Models = append(g.Models, spec.ID)
		if g.Python == "" && strings.TrimSpace(spec.Python) != "" {
			g.Python = strings.TrimSpace(spec.Python)
		}
	}
	// 只有一个共享环境时不用在界面上摆切换器（单模型应用别显得复杂）
	out := make([]EnvGroup, 0, len(order))
	for _, name := range order {
		g := byName[name]
		g.VenvDir = c.Paths.VenvDirFor(name)
		g.Active = name == active
		if _, err := os.Stat(g.VenvDir); err == nil {
			g.Created = true
		}
		if name != "" && g.Note == "" {
			g.Note = c.groupNote(name)
		}
		g.Problem = c.groupProblem(*g)
		out = append(out, *g)
	}
	return out
}

// groupNote 说明这个组为什么要单独一个环境（取模型描述的第一句）。
func (c *Core) groupNote(group string) string {
	for _, spec := range c.Catalog.All() {
		if strings.TrimSpace(spec.Venv) != group {
			continue
		}
		desc := strings.TrimSpace(spec.Description)
		if desc == "" {
			continue
		}
		if idx := strings.IndexAny(desc, "。；"); idx > 0 {
			return desc[:idx+len("。")]
		}
		return desc
	}
	return ""
}

// loadActiveGroup 从 `config/env.toml` 读激活的组；没有就回共享主环境。
func (c *Core) loadActiveGroup() string {
	raw, err := os.ReadFile(c.Paths.EnvSettingsFile())
	if err != nil {
		return ""
	}
	var settings envSettings
	if _, err := toml.Decode(string(raw), &settings); err != nil {
		return ""
	}
	group := strings.TrimSpace(settings.Active)
	// 清单里已经没有这个组了（用户删了模型）→ 退回共享环境
	if group != "" && !c.groupKnown(group) {
		c.Events.Warn("env", "清单里没有环境组 "+group+" 了，退回共享环境")
		return ""
	}
	return group
}

func (c *Core) groupKnown(group string) bool {
	group = strings.TrimSpace(group)
	if group == "" {
		return true
	}
	for _, spec := range c.Catalog.All() {
		if strings.TrimSpace(spec.Venv) == group {
			return true
		}
	}
	return false
}

// SetActiveEnvGroup 切换激活的环境组（空 = 共享主环境）。
//
// 切换会先把所有 worker 停掉：它们跑在旧环境的 python 里，留着也没用了。
// venv 不存在时顺手建一个，这样「激活」之后就能直接装依赖 / 下权重。
func (c *Core) SetActiveEnvGroup(group string) error {
	group = strings.TrimSpace(group)
	if !c.groupKnown(group) {
		return fmt.Errorf("%w：%s", ErrNoGroup, group)
	}
	if c.ActiveEnvGroup() == group {
		// 还是建一下 venv：用户可能刚切过来就点了「激活」
		if err := c.ensureGroupVenv(group); err != nil {
			return err
		}
		return nil
	}

	c.DeactivateAll()

	c.envMu.Lock()
	c.activeGroup = group
	// 立刻把这一组的句柄建出来（含基础解释器解析），后面 ensureGroupVenv 直接用
	if group != "" {
		if e, ok := c.envs[group]; ok {
			e.SetBase(c.resolveBaseLocked(group))
		} else {
			e := pyenv.New(c.Env.PythonDir(), c.Paths.VenvDirFor(group))
			e.SetBase(c.resolveBaseLocked(group))
			c.envs[group] = e
		}
	}
	c.envMu.Unlock()

	if err := c.persistActiveGroup(group); err != nil {
		return err
	}

	label := c.groupLabel(group)
	if want := c.groupPython(group); want != "" {
		c.Events.Info("env", fmt.Sprintf("已激活 %s（python %s，venv: %s）", label, want, c.Paths.VenvDirFor(group)))
	} else {
		c.Events.Info("env", fmt.Sprintf("已激活 %s（venv: %s）", label, c.Paths.VenvDirFor(group)))
	}
	if group != "" {
		c.Events.Info("env", "其他模型的依赖和这组冲突，已按不可用处理；换回去到「Python 环境」页切「"+MainEnvLabel+"」")
	}
	if err := c.ensureGroupVenv(group); err != nil {
		// 切换本身是成功的（指针已经指过去了），缺解释器这类问题留给环境页一直提示
		c.Events.Warn("env", err.Error())
	}
	return nil
}

// persistActiveGroup 落盘激活状态。
func (c *Core) persistActiveGroup(group string) error {
	file := c.Paths.EnvSettingsFile()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return fmt.Errorf("创建目录失败: %s: %w", filepath.Dir(file), err)
	}
	body := "# 当前激活的 python 环境组（空 = 共享环境）\nactive = " + fmt.Sprintf("%q", group) + "\n"
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", file, err)
	}
	return nil
}

// ensureGroupVenv 保证这个组的 venv 存在（建 venv 要几秒，失败只警告不拦人）。
func (c *Core) ensureGroupVenv(group string) error {
	env := c.envFor(group)
	if pyenv.FileExists(env.VenvPython()) {
		return nil
	}
	if want := c.groupPython(group); want != "" && !c.groupBaseMatches(group, want) {
		return fmt.Errorf("%s 要 python %s，本机没找到：到「Python 环境」页下载一个 %s 再激活",
			c.groupLabel(group), want, want)
	}
	mu := c.groupLock(group)
	mu.Lock()
	defer mu.Unlock()
	if pyenv.FileExists(env.VenvPython()) {
		return nil
	}
	if err := env.EnsureVenv(c.Events); err != nil {
		c.Events.Warn("env", "创建 "+c.groupLabel(group)+" 的 venv 失败："+err.Error())
		return err
	}
	return nil
}

// groupProblem 描述一个组现在缺什么，给「Python 环境」页显示。
func (c *Core) groupProblem(g EnvGroup) string {
	if g.Created {
		return ""
	}
	if g.Python != "" && !c.groupBaseMatches(g.Name, g.Python) {
		return fmt.Sprintf("本机没有 python %s：先在下面下载一个 %s，再激活这组", g.Python, g.Python)
	}
	return "venv 还没建：激活时会自动建"
}

// groupBaseMatches 判断本机有没有满足版本的可用解释器。
func (c *Core) groupBaseMatches(group, want string) bool {
	for _, item := range c.Pythons.Report(false).Interpreters {
		if item.Usable && strings.HasPrefix(item.Version, want) {
			return true
		}
	}
	return false
}

// groupLock 返回某个组的安装互斥锁（不同 venv 可以并行装，同一个不能）。
func (c *Core) groupLock(group string) *sync.Mutex {
	c.envMu.Lock()
	defer c.envMu.Unlock()
	if c.groupLocks == nil {
		c.groupLocks = map[string]*sync.Mutex{}
	}
	group = strings.TrimSpace(group)
	mu, ok := c.groupLocks[group]
	if !ok {
		mu = &sync.Mutex{}
		c.groupLocks[group] = mu
	}
	return mu
}

// blockedByVenv 判断这条模型是不是被「当前激活的是别的环境」挡住。
//
// 这是本轮要的互斥：激活 IndexTTS 2 时，共享环境里的模型一律不可用；反之亦然。
func (c *Core) blockedByVenv(spec models.ModelSpec) error {
	active := c.ActiveEnvGroup()
	mine := strings.TrimSpace(spec.Venv)
	if mine == active {
		return nil
	}
	return fmt.Errorf("%s 用的是「%s」，当前激活的是「%s」：到「Python 环境」页切过去再用（两边的 venv 互不覆盖）",
		spec.Name, c.groupLabel(mine), c.groupLabel(active))
}

// sourceDir 返回模型官方源码目录的绝对路径（空 = 这个模型不需要源码）。
func (c *Core) sourceDir(spec models.ModelSpec) string {
	raw := strings.TrimSpace(spec.Source)
	if raw == "" {
		return ""
	}
	if filepath.IsAbs(raw) {
		return raw
	}
	return filepath.Join(c.Paths.Root, raw)
}

// EnvReport 汇总环境状态：激活组的细状态 + 所有组。
func (c *Core) EnvReport() EnvReport {
	tool := "venv"
	if pyenv.DetectUv() != nil {
		tool = "uv"
	}
	active := c.ActiveEnvGroup()
	status := c.envFor(active).Status(tool)
	return EnvReport{EnvStatus: status, Active: active, Groups: c.EnvGroups()}
}

// groupStatus 取某个组的细状态（激活组）或粗状态（没激活的组）。
func (c *Core) groupStatus(group, tool string) pyenv.EnvStatus {
	if strings.TrimSpace(group) == c.ActiveEnvGroup() {
		return c.envFor(group).Status(tool)
	}
	return c.envFor(group).TerseStatus(tool)
}

// ErrNoGroup 是「清单里没有这个环境组」。
var ErrNoGroup = errors.New("环境组不存在")

// setBaseAll 把新的基础解释器同步给所有已建的环境句柄。
//
// 共享环境的 venv 是启动时建的，专用环境可能还没建；两者都要记住选择，
// 不然切过去还是用旧解释器（`BaseMismatch` 会一直亮红灯）。
func (c *Core) setBaseAll(base *string) {
	c.envMu.Lock()
	defer c.envMu.Unlock()
	c.Env.SetBase(base)
	for _, env := range c.envs {
		env.SetBase(base)
	}
}

// ensureSource 确保模型要跑的官方源码在本地（不需要源码的模型直接过）。
func (c *Core) ensureSource(spec models.ModelSpec) error {
	dir := c.sourceDir(spec)
	if dir == "" {
		return nil
	}
	repo := strings.TrimSpace(asString(spec.Options["source_repo"]))
	if repo == "" {
		repo = strings.TrimSpace(spec.Homepage)
	}
	if repo == "" || !strings.Contains(repo, "github.com") {
		// 没有可下载的地址：只要目录里已经有东西就算过（用户手工放的）
		if _, err := os.Stat(filepath.Join(dir, "pyproject.toml")); err == nil {
			return nil
		}
		return fmt.Errorf("%s 要官方源码，但没有配 source_repo（或手工把代码放到 %s）", spec.Name, dir)
	}
	return source.Ensure(source.Spec{
		Repo:   repo,
		Ref:    asString(spec.Options["source_ref"]),
		Dir:    dir,
		Needed: asString(spec.Options["source_marker"]),
	}, c.Events)
}

// asString 把 options 里的任意值读成字符串。
func asString(v any) string {
	switch got := v.(type) {
	case nil:
		return ""
	case string:
		return got
	case fmt.Stringer:
		return got.String()
	default:
		return fmt.Sprintf("%v", got)
	}
}
