// Package hub 探测 HuggingFace Hub 元数据。
//
// 由于模型仓库可能不存在 / 需要授权 / 被镜像代理，这里把探测结果建模成
// “可选信息”而不是硬失败：UI 上会明确显示“探测失败”和原因。
//
// 端点解析：显式给了 `HF_ENDPOINT` 就只认它；否则先试官方站，网络不通
// （或 5xx / 429）时自动退到 `hf-mirror.com`，并把真正通的端点记住 ——
// 后面下载权重（python worker 读同一个环境变量）也走这个端点。
package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// 官方站。
const DefaultEndpoint = "https://huggingface.co"

// 官方站不通时的镜像（同一个 API 形状，`/api/models/...` 也支持）。
const MirrorEndpoint = "https://hf-mirror.com"

// RepoFile 是 Hub 上的一个文件。
type RepoFile struct {
	Name  string  `json:"name"`
	Bytes *uint64 `json:"bytes"`
}

// RepoInfo 是一次探测的结论。
type RepoInfo struct {
	Repo         string     `json:"repo"`
	Exists       bool       `json:"exists"`
	Reachable    bool       `json:"reachable"`
	Endpoint     string     `json:"endpoint"`
	PipelineTag  *string    `json:"pipeline_tag"`
	LibraryName  *string    `json:"library_name"`
	Tags         []string   `json:"tags"`
	Files        []RepoFile `json:"files"`
	TotalBytes   uint64     `json:"total_bytes"`
	Downloads    uint64     `json:"downloads"`
	Likes        uint64     `json:"likes"`
	LastModified *string    `json:"last_modified"`
	Gated        bool       `json:"gated"`
	Private      bool       `json:"private"`
	Error        *string    `json:"error"`
}

// Failure 造一个失败结论。
func Failure(repo, endpoint, reason string) *RepoInfo {
	msg := reason
	return &RepoInfo{Repo: repo, Endpoint: endpoint, Error: &msg, Tags: []string{}, Files: []RepoFile{}}
}

// StructureHint 粗略判断仓库结构，给 UI 一个“像什么模型”的提示。
//
// 注意顺序：`coqui/XTTS-v2` 这种官方发布版里也有 `config.json`（Coqui 自己的
// trainer 配置），光看 `config.json` 会误判成 transformers 权重。所以先认 Hub
// 给的 `library_name`，再从文件组合上认 Coqui（model.pth + 说话人表 / dvae）。
func (r *RepoInfo) StructureHint() string {
	has := func(pattern string) bool {
		for _, file := range r.Files {
			if strings.Contains(file.Name, pattern) {
				return true
			}
		}
		return false
	}

	switch strings.ToLower(derefString(r.LibraryName)) {
	case "coqui":
		return "Coqui TTS 权重（model.pth）"
	}

	switch {
	case has(".gguf"):
		return "GGUF 权重"
	case has(".onnx"):
		return "ONNX 权重"
	case coquiLayout(has):
		return "Coqui TTS 权重（model.pth）"
	case has("modeling_") || has("config.json"):
		return "transformers 权重"
	case has(".safetensors") || has(".bin"):
		return "PyTorch 权重"
	default:
		return "未知结构"
	}
}

// coquiLayout 认 Coqui 官方发布版的标志文件：权重是 `model.pth`，说话人表叫
// `speakers_xtts.pth` / `speakers.pth`，还有 XTTS 的 `dvae.pth`、`mel_stats.pth`。
// XTTS-v2 的权重不走 safetensors，带 safetensors 的仓库基本不是它。
func coquiLayout(has func(string) bool) bool {
	if has(".safetensors") {
		return false
	}
	if has("speakers_xtts") || has("speakers.pth") || has("dvae.pth") || has("mel_stats.pth") {
		return true
	}
	return has("model.pth") && has("config.json")
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// ResolveCandidates 给出端点候选：显式的 `HF_ENDPOINT` 优先，否则「官方站 → 镜像」。
func ResolveCandidates(explicit string) []string {
	if trimmed := strings.TrimRight(strings.TrimSpace(explicit), "/"); trimmed != "" {
		return []string{trimmed}
	}
	return []string{DefaultEndpoint, MirrorEndpoint}
}

// Retryable 表示这个状态码值得换个端点再试（404/401/403 换镜像也不会变好）。
func Retryable(status int) bool {
	if status >= 200 && status <= 299 {
		return false
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return false
	}
	return true
}

// probe 是一次探测的结论种类。
type probeKind int

const (
	probeFinal probeKind = iota
	probeRetry
)

type probe struct {
	kind probeKind
	info *RepoInfo
}

// fetchFunc 由调用方提供取数方式（测试里塞假的，不碰网络）。
type fetchFunc func(repo, endpoint string) probe

// Client 是带端点记忆的 Hub 客户端。
type Client struct {
	mu         sync.Mutex
	endpoint   string
	candidates []string
	http       *http.Client
}

// New 按环境变量 `HF_ENDPOINT` 构造。
func New(explicit string) *Client {
	return WithCandidates(ResolveCandidates(explicit))
}

// WithCandidates 用给定候选端点构造（第一个作为当前端点）。
func WithCandidates(candidates []string) *Client {
	endpoint := DefaultEndpoint
	if len(candidates) > 0 {
		endpoint = candidates[0]
	}
	return &Client{
		endpoint:   endpoint,
		candidates: candidates,
		http: &http.Client{
			Timeout: 12 * time.Second,
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				MaxIdleConns:          16,
				IdleConnTimeout:       30 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 12 * time.Second,
			},
		},
	}
}

// Endpoint 是当前在用的端点。
func (c *Client) Endpoint() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.endpoint
}

// Candidates 是备选端点（给日志和 UI 提示用）。
func (c *Client) Candidates() []string {
	out := make([]string, len(c.candidates))
	copy(out, c.candidates)
	return out
}

// ModelInfo 探测一个仓库。
func (c *Client) ModelInfo(repo string) (*RepoInfo, error) {
	if strings.TrimSpace(repo) == "" {
		return &RepoInfo{Tags: []string{}, Files: []RepoFile{}}, nil
	}
	info := c.Probe(repo, c.query)
	return info, nil
}

// Probe 逐个端点试，直到有定论。
func (c *Client) Probe(repo string, fetch fetchFunc) *RepoInfo {
	var last *RepoInfo
	for _, endpoint := range c.candidates {
		result := fetch(repo, endpoint)
		if result.kind == probeFinal {
			c.remember(endpoint)
			return result.info
		}
		last = result.info
	}
	if last != nil {
		return last
	}
	return Failure(repo, c.Endpoint(), "没有可用的 Hub 端点")
}

// remember 记住真正通的那个端点：后面 worker 下载权重也用它。
func (c *Client) remember(endpoint string) {
	c.mu.Lock()
	c.endpoint = endpoint
	c.mu.Unlock()
}

func (c *Client) query(repo, endpoint string) probe {
	url := fmt.Sprintf("%s/api/models/%s?blobs=true", strings.TrimRight(endpoint, "/"), repo)
	resp, err := c.http.Get(url)
	if err != nil {
		return probe{kind: probeRetry, info: Failure(repo, endpoint, "网络错误: "+err.Error())}
	}
	defer resp.Body.Close()

	if !(resp.StatusCode >= 200 && resp.StatusCode <= 299) {
		if !Retryable(resp.StatusCode) {
			var reason string
			switch resp.StatusCode {
			case http.StatusNotFound:
				reason = "仓库不存在或不可见（404）"
			case http.StatusUnauthorized, http.StatusForbidden:
				reason = fmt.Sprintf("仓库需要授权（HTTP %d）", resp.StatusCode)
			default:
				reason = fmt.Sprintf("Hub 返回 HTTP %d", resp.StatusCode)
			}
			return probe{kind: probeFinal, info: Failure(repo, endpoint, reason)}
		}
		return probe{kind: probeRetry, info: Failure(repo, endpoint, fmt.Sprintf("Hub 返回 HTTP %d", resp.StatusCode))}
	}

	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return probe{kind: probeRetry, info: Failure(repo, endpoint, "解析 Hub 响应失败: "+err.Error())}
	}
	return probe{kind: probeFinal, info: Parse(repo, endpoint, body)}
}

// Parse 把 Hub 的 JSON 响应转成 RepoInfo。
func Parse(repo, endpoint string, body map[string]any) *RepoInfo {
	strs := func(key string) []string {
		list, ok := body[key].([]any)
		if !ok {
			return []string{}
		}
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	optStr := func(key string) *string {
		if s, ok := body[key].(string); ok && s != "" {
			return &s
		}
		return nil
	}
	num := func(key string) uint64 {
		if f, ok := body[key].(float64); ok && f > 0 {
			return uint64(f)
		}
		return 0
	}

	files := []RepoFile{}
	var total uint64
	if siblings, ok := body["siblings"].([]any); ok {
		for _, item := range siblings {
			sib, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name, _ := sib["rfilename"].(string)
			if name == "" {
				name, _ = sib["path"].(string)
			}
			if name == "" {
				continue
			}
			var bytes *uint64
			if f, ok := sib["size"].(float64); ok {
				size := uint64(f)
				bytes = &size
				total += size
			}
			files = append(files, RepoFile{Name: name, Bytes: bytes})
		}
	}

	gated := false
	if raw, ok := body["gated"]; ok && raw != nil {
		if flag, isBool := raw.(bool); !isBool || flag {
			gated = true
		}
	}
	private, _ := body["private"].(bool)

	return &RepoInfo{
		Repo:         repo,
		Exists:       true,
		Reachable:    true,
		Endpoint:     endpoint,
		PipelineTag:  optStr("pipeline_tag"),
		LibraryName:  optStr("library_name"),
		Tags:         strs("tags"),
		Files:        files,
		TotalBytes:   total,
		Downloads:    num("downloads"),
		Likes:        num("likes"),
		LastModified: optStr("lastModified"),
		Gated:        gated,
		Private:      private,
	}
}

// ErrNoEndpoint 在没有任何可用端点时返回。
var ErrNoEndpoint = errors.New("没有可用的 Hub 端点")
