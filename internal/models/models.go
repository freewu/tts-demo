// Package models 解析模型清单（`config/models.toml`），并把内置默认清单合并进来。
package models

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/bluefrog/tts-manager/internal/paths"
)

// Voice 是模型声明的一个音色。
type Voice struct {
	ID       string  `toml:"id" json:"id"`
	Name     string  `toml:"name" json:"name"`
	Language *string `toml:"language" json:"language"`
	Gender   *string `toml:"gender" json:"gender"`
}

// ModelSpec 是清单里的一条模型定义。
type ModelSpec struct {
	ID     string `toml:"id" json:"id"`
	Name   string `toml:"name" json:"name"`
	Engine string `toml:"engine" json:"engine"`
	Repo   string `toml:"repo" json:"repo"`
	// Homepage 是这个模型的官方页面（项目主页 / 模型仓库页），UI 上「官网」直接打开。
	// 清单里不写也行：Repo 不为空就按 HuggingFace 仓库页拼出来（见 HomepageURL）。
	Homepage    string   `toml:"homepage" json:"homepage"`
	Description string   `toml:"description" json:"description"`
	Languages   []string `toml:"languages" json:"languages"`
	Voices      []Voice  `toml:"voices" json:"voices"`
	SampleRate  uint32   `toml:"sample_rate" json:"sample_rate"`
	Extras      []string `toml:"extras" json:"extras"`
	RequiresGPU bool     `toml:"requires_gpu" json:"requires_gpu"`
	// Platforms 限定这条模型只在某些系统上出现（`["windows"]`）。空表示不限。
	Platforms []string `toml:"platforms" json:"platforms"`
	// Clone 表示这个模型能做零样本克隆（需要一段参考音频）。
	Clone bool `toml:"clone" json:"clone"`
	// Venv 是这条模型用的**专用 python 环境**组名。空表示和大家共用主环境。
	// 依赖跟别人打架的模型（IndexTTS 2 要 torch 2.8 / python <3.12，
	// breeze 要 torch 2.9）各占一组，装在自己的 venv 里互不影响。
	Venv string `toml:"venv" json:"venv,omitempty"`
	// Python 是该组需要的解释器版本（`3.11`）。空表示用当前选中的基础解释器。
	Python string `toml:"python" json:"python,omitempty"`
	// Source 是要跑官方仓库代码时的源码目录（`runtime/index-tts` 这种相对
	// 数据目录的写法，也可以写绝对路径）。空表示这个模型不需要额外源码。
	Source string `toml:"source" json:"source,omitempty"`
	// Hidden 表示这条只在清单里存在、不进模型列表（自测 / 占位模型用）。
	// 按 id 仍然能调到，`tts say --model <id>` 这类调试路径不受影响。
	Hidden   bool           `toml:"hidden" json:"hidden"`
	SizeHint string         `toml:"size_hint" json:"size_hint"`
	Tags     []string       `toml:"tags" json:"tags"`
	Featured bool           `toml:"featured" json:"featured"`
	Probe    bool           `toml:"probe" json:"probe"`
	Options  map[string]any `toml:"options" json:"options"`
}

// OptionsJSON 返回透传给 worker 的引擎参数（永不返回 nil）。
func (m ModelSpec) OptionsJSON() map[string]any {
	if m.Options == nil {
		return map[string]any{}
	}
	return m.Options
}

// Isolated 表示这条模型跑在专用环境里（不是共享主 venv）。
func (m ModelSpec) Isolated() bool { return strings.TrimSpace(m.Venv) != "" }

// HomepageURL 是这个模型的官方页面：清单里写了 homepage 就用它，
// 没写就按 HuggingFace 仓库拼（大多数模型的「官网」就是它在 Hub 上的页面）。
// 两样都没有（比如本地 coqui 权重）返回空字符串，UI 就不露出入口。
func (m ModelSpec) HomepageURL() string {
	if home := strings.TrimSpace(m.Homepage); home != "" {
		return home
	}
	if repo := strings.TrimSpace(m.Repo); repo != "" {
		return "https://huggingface.co/" + repo
	}
	return ""
}

// RepoCacheDir 是 HuggingFace 缓存目录名，例如 `models--BreezeBlue--Breeze-TTS-2`。
func (m ModelSpec) RepoCacheDir() string {
	owner, name, ok := strings.Cut(m.Repo, "/")
	if !ok || owner == "" || name == "" {
		return ""
	}
	return fmt.Sprintf("models--%s--%s", owner, name)
}

type catalogFile struct {
	Models []ModelSpec `toml:"models"`
}

// Catalog 是合并后的模型清单。
type Catalog struct {
	models  []ModelSpec
	sources []string
}

// Load 按「内置默认 → 仓库内 config/models.toml → $TTS_MODELS_FILE → $TTS_HOME/config/models.toml」
// 的顺序合并，后加载的同 id 条目覆盖先前的（顺序按首次出现）。
func Load(p *paths.Paths, builtin string) (*Catalog, error) {
	byID := map[string]ModelSpec{}
	var order []string
	var sources []string

	ingest := func(raw, origin string) error {
		var parsed catalogFile
		if _, err := toml.Decode(raw, &parsed); err != nil {
			return fmt.Errorf("解析模型清单失败: %s: %w", origin, err)
		}
		sources = append(sources, origin)
		for _, spec := range parsed.Models {
			if strings.TrimSpace(spec.ID) == "" {
				continue
			}
			if _, seen := byID[spec.ID]; !seen {
				order = append(order, spec.ID)
			}
			byID[spec.ID] = spec
		}
		return nil
	}

	if err := ingest(builtin, "builtin"); err != nil {
		return nil, err
	}

	candidates := []string{p.DevConfigFile(), strings.TrimSpace(os.Getenv("TTS_MODELS_FILE")), p.ConfigFile()}
	for _, file := range candidates {
		if file == "" {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		if err := ingest(string(raw), file); err != nil {
			return nil, err
		}
	}

	out := make([]ModelSpec, 0, len(order))
	for _, id := range order {
		spec, ok := byID[id]
		if !ok {
			continue
		}
		if spec.Languages == nil {
			spec.Languages = []string{}
		}
		if spec.Voices == nil {
			spec.Voices = []Voice{}
		}
		if spec.Extras == nil {
			spec.Extras = []string{}
		}
		if spec.Platforms == nil {
			spec.Platforms = []string{}
		}
		if spec.Tags == nil {
			spec.Tags = []string{}
		}
		// 官网地址在加载阶段就补齐：这样不管清单里写不写、
		// /api/models 出去的每条记录都能直接拿去打开。
		spec.Homepage = spec.HomepageURL()
		if !PlatformAllowed(spec) {
			continue
		}
		out = append(out, spec)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("模型清单为空")
	}
	return &Catalog{models: out, sources: sources}, nil
}

// Platform 是当前系统名，测试里可以临时改（默认 runtime.GOOS）。
var Platform = runtime.GOOS

// PlatformAllowed 判断一条模型在当前系统上要不要出现在列表里。
//
// 空 Platforms = 全平台可见；否则要包含当前系统（`windows` / `linux` / `darwin`）。
// 典型用法：`edge-tts` 只在 Windows 上露出，其它系统干脆别让人看见。
func PlatformAllowed(spec ModelSpec) bool {
	if len(spec.Platforms) == 0 {
		return true
	}
	for _, name := range spec.Platforms {
		if strings.EqualFold(strings.TrimSpace(name), Platform) {
			return true
		}
	}
	return false
}

// All 返回全部模型（顺序稳定）。
func (c *Catalog) All() []ModelSpec { return c.models }

// Get 按 id 查模型。
func (c *Catalog) Get(id string) (ModelSpec, bool) {
	for _, spec := range c.models {
		if spec.ID == id {
			return spec, true
		}
	}
	return ModelSpec{}, false
}

// Sources 返回清单来源（按加载顺序）。
func (c *Catalog) Sources() []string { return c.sources }

// SortedIDs 是给测试与 CLI 用的稳定 id 列表。
func (c *Catalog) SortedIDs() []string {
	ids := make([]string, 0, len(c.models))
	for _, spec := range c.models {
		ids = append(ids, spec.ID)
	}
	sort.Strings(ids)
	return ids
}

// ---------------------------------------------------------------- 用户目录副本

// seedStamp 是写用户副本时打的那行摘要头：`# 摘要: <body 的 sha256 前 16 位>`。
//
// 有它才能分清「这份副本还是我们当初写的」和「用户自己改过」——
// 前者可以跟着内置清单升级，后者必须原样留着（手改的是用户的资产）。
const seedStamp = "# 摘要: "

// userCopyDigest 算清单正文的摘要。
func userCopyDigest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:8])
}

// lookupUserCopy 决定用户副本要不要更新，返回新的文件内容（空表示不动）。
//
// 规则：
//   - 文件不存在 → 写一份带摘要头的副本；
//   - 摘要头对得上正文 → 说明没人改过，跟内置清单不一致就换成新的；
//   - 摘要头对不上 / 没有摘要头 → 当成用户手改过，一律不动。
func lookupUserCopy(existing, builtin string) (string, bool) {
	if existing == "" {
		return seedStamp + userCopyDigest(builtin) + "\n" + builtin, true
	}
	firstLine, rest, _ := strings.Cut(existing, "\n")
	stamp, ok := strings.CutPrefix(firstLine, seedStamp)
	if !ok || strings.TrimSpace(stamp) != userCopyDigest(rest) {
		return "", false
	}
	if rest == builtin {
		return "", false
	}
	return seedStamp + userCopyDigest(builtin) + "\n" + builtin, true
}

// SyncUserCopy 让用户目录里的清单副本跟上内置清单（首次运行会创建）。
//
// 只覆盖「没被改过」的副本：摘要对得上 = 还是我们当初写的，可以放心换新；
// 用户手改过的文件保持原样，宁可让他的改动继续生效。
func SyncUserCopy(path, builtin string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	next, write := lookupUserCopy(string(raw), builtin)
	if !write {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(next), 0o644)
}

// UserCopyLags 报告用户副本是不是明显落后于内置清单（没法判断时返回 false）。
//
// 老版本写副本时没打摘要头，这里只能粗略判断：正文跟内置清单不一样就算落后，
// 让调用方在日志里提一句「这份副本可能没跟上新版本」，用户自己决定删不删。
func UserCopyLags(path, builtin string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	body := string(raw)
	firstLine, rest, _ := strings.Cut(body, "\n")
	if stamp, ok := strings.CutPrefix(firstLine, seedStamp); ok && strings.TrimSpace(stamp) == userCopyDigest(rest) {
		return false // 有摘要头而且是原样的，SyncUserCopy 已经处理过了
	}
	return body != builtin
}
