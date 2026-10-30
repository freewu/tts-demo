// Package models 解析模型清单（`config/models.toml`），并把内置默认清单合并进来。
package models

import (
	"fmt"
	"os"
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
	ID          string   `toml:"id" json:"id"`
	Name        string   `toml:"name" json:"name"`
	Engine      string   `toml:"engine" json:"engine"`
	Repo        string   `toml:"repo" json:"repo"`
	Description string   `toml:"description" json:"description"`
	Languages   []string `toml:"languages" json:"languages"`
	Voices      []Voice  `toml:"voices" json:"voices"`
	SampleRate  uint32   `toml:"sample_rate" json:"sample_rate"`
	Extras      []string `toml:"extras" json:"extras"`
	RequiresGPU bool     `toml:"requires_gpu" json:"requires_gpu"`
	// Platforms 限定这条模型只在某些系统上出现（`["windows"]`）。空表示不限。
	Platforms []string `toml:"platforms" json:"platforms"`
	// Clone 表示这个模型能做零样本克隆（需要一段参考音频）。
	Clone    bool           `toml:"clone" json:"clone"`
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
