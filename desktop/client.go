package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ------------------------------------------------------------------ API 类型
//
// 与 tts-server 的 JSON 保持一一对应（internal/api/api.go）。

// Voice 是模型声明的一个音色。
type Voice struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Language string `json:"language"`
}

// ModelSpec 是 config/models.toml 里的一条模型定义（服务端 flatten 展开）。
type ModelSpec struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Engine string `json:"engine"`
	Repo   string `json:"repo"`
	// Homepage 是模型官网 / 项目页（后端已按 repo 补全，空 = 真的没有）。
	Homepage    string   `json:"homepage"`
	Description string   `json:"description"`
	Languages   []string `json:"languages"`
	Voices      []Voice  `json:"voices"`
	SampleRate  uint32   `json:"sample_rate"`
	Extras      []string `json:"extras"`
	RequiresGPU bool     `json:"requires_gpu"`
	// Clone 表示这个模型能做零样本克隆（合成页会露出「克隆音色」）。
	Clone    bool     `json:"clone"`
	SizeHint string   `json:"size_hint"`
	Tags     []string `json:"tags"`
	Featured bool     `json:"featured"`
	Probe    bool     `json:"probe"`
}

// ModelRuntime 是 worker 的实时状态：idle | preparing | ready | running | error。
type ModelRuntime struct {
	State     string         `json:"state"`
	Message   *string        `json:"message"`
	UpdatedAt uint64         `json:"updated_at"`
	Voices    []string       `json:"voices"`
	Progress  *ProgressState `json:"progress"`
}

// ProgressBytes 是带字节数的进度细节。
type ProgressBytes struct {
	Done       uint64 `json:"done"`
	Total      uint64 `json:"total"`
	FilesDone  uint32 `json:"files_done"`
	FilesTotal uint32 `json:"files_total"`
}

// ProgressState 是 worker 上报的实时进度（下载 / 加载）。
type ProgressState struct {
	Stage     string         `json:"stage"`
	Percent   *float64       `json:"percent"`
	Message   *string        `json:"message"`
	Bytes     *ProgressBytes `json:"bytes"`
	UpdatedAt uint64         `json:"updated_at"`
}

// WeightsStatus 是权重下载状态（决定能不能激活）。
type WeightsStatus struct {
	State           string `json:"state"` // missing | partial | downloading | ready
	DownloadedBytes uint64 `json:"downloaded_bytes"`
	TotalBytes      uint64 `json:"total_bytes"`
	FilesDone       uint32 `json:"files_done"`
	FilesTotal      uint32 `json:"files_total"`
	// File 是当前正在下的文件，以及它自己的进度。
	File           *string  `json:"file"`
	FileBytes      uint64   `json:"file_bytes"`
	FileTotalBytes uint64   `json:"file_total_bytes"`
	Percent        *float64 `json:"percent"`
	Message        *string  `json:"message"`
	UpdatedAt      uint64   `json:"updated_at"`
}

// Ready 表示权重已下完，可以激活。
func (w WeightsStatus) Ready() bool { return w.State == "ready" }

// RepoFile 是 Hub 上的一个文件。
type RepoFile struct {
	Name  string `json:"name"`
	Bytes *uint64
}

// HubInfo 是 HuggingFace 仓库探测结果。
type HubInfo struct {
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

// ModelInfo 是 /api/models 的一条记录。
type ModelInfo struct {
	ModelSpec
	Runtime       ModelRuntime  `json:"runtime"`
	Active        bool          `json:"active"`
	Installed     bool          `json:"installed"`
	WeightsCached bool          `json:"weights_cached"`
	Weights       WeightsStatus `json:"weights"`
	Hub           *HubInfo      `json:"hub"`
	// Usable 表示本机能不能跑（例如 requires_gpu 但没检测到 CUDA 时是 false）。
	Usable bool `json:"usable"`
	// BlockedReason 是不能用的原因，直接展示给用户。
	BlockedReason string `json:"blocked_reason"`
}

// EnvGroup 是一组共用一个 venv 的模型（共享环境 + 各模型的专用环境）。
type EnvGroup struct {
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	VenvDir string   `json:"venv_dir"`
	Python  string   `json:"python"`
	Models  []string `json:"models"`
	Active  bool     `json:"active"`
	Created bool     `json:"created"`
	Note    string   `json:"note"`
	Problem string   `json:"problem"`
}

// EnvStatus 是 python 虚拟环境的状态。
type EnvStatus struct {
	Ready        bool     `json:"ready"`
	Tool         string   `json:"tool"`
	SystemPython *string  `json:"system_python"`
	PythonVer    *string  `json:"python_version"`
	VenvPython   *string  `json:"venv_python"`
	Extras       []string `json:"extras"`
	Modules      []string `json:"modules"`
	BasePython   *string  `json:"base_python"`
	VenvBase     *string  `json:"venv_base"`
	BaseMismatch bool     `json:"base_mismatch"`
	Message      string   `json:"message"`
	// ActiveGroup 是当前激活的环境组（空 = 共享环境）。
	ActiveGroup string `json:"active_group"`
}

// Interpreter 是一个可用的 python 解释器。
type Interpreter struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Version  string `json:"version"`
	Source   string `json:"source"`
	Label    string `json:"label"`
	Usable   bool   `json:"usable"`
	Selected bool   `json:"selected"`
}

// PythonReport 是 python 管理面板的数据。
type PythonReport struct {
	Selected     *string           `json:"selected"`
	Auto         *string           `json:"auto"`
	Interpreters []Interpreter     `json:"interpreters"`
	Managed      map[string]string `json:"managed"`
	ManagedBytes uint64            `json:"managed_bytes"`
	Platform     string            `json:"platform"`
	CanDownload  bool              `json:"can_download"`
	Recommended  []string          `json:"recommended"`
	Message      string            `json:"message"`
}

// DirPair 是两个目录的实际路径（服务端解析后的）。
type DirPair struct {
	ModelsDir string `json:"models_dir"`
	OutDir    string `json:"out_dir"`
}

// LayoutSettings 是用户配置的目录（null = 用默认值）。
type LayoutSettings struct {
	ModelsDir *string `json:"models_dir"`
	OutDir    *string `json:"out_dir"`
}

// SettingsResponse 是 GET /api/settings 的返回。
type SettingsResponse struct {
	Layout   LayoutSettings `json:"layout"`
	DirPair                 // 生效中的目录（models_dir / out_dir）
	Defaults DirPair        `json:"defaults"`
	Root     string         `json:"root"`
}

// HistoryEntry 是一条生成记录（/api/history）。
type HistoryEntry struct {
	File       string  `json:"file"`
	Path       string  `json:"path"`
	AudioURL   string  `json:"audio_url"`
	Bytes      uint64  `json:"bytes"`
	CreatedAt  uint64  `json:"created_at"`
	Model      *string `json:"model"`
	Voice      *string `json:"voice"`
	Text       *string `json:"text"`
	SampleRate *uint32 `json:"sample_rate"`
	DurationMS *uint64 `json:"duration_ms"`
}

// SynthResult 是一次合成的结果。
type SynthResult struct {
	Model      string  `json:"model"`
	Voice      *string `json:"voice"`
	AudioPath  string  `json:"audio_path"`
	AudioURL   string  `json:"audio_url"`
	SampleRate uint32  `json:"sample_rate"`
	DurationMS uint64  `json:"duration_ms"`
}

// SynthJob 是一次异步合成的状态。
//
// `POST /api/synthesize` 只排队并返回它（202），推理在后台跑；
// 客户端轮询 `GET /api/synthesize/{id}`，每个请求都是毫秒级，
// 十几分钟的推理也不会被 http.Client 的超时掐断。
type SynthJob struct {
	ID        string       `json:"id"`
	Model     string       `json:"model"`
	Text      string       `json:"text"`
	State     string       `json:"state"` // queued / running / done / failed
	ElapsedMS uint64       `json:"elapsed_ms"`
	Result    *SynthResult `json:"result"`
	Error     string       `json:"error"`
}

// Done 报告任务是否已经有结论。
func (j SynthJob) Done() bool { return j.State == "done" || j.State == "failed" }

// VoiceFile 是克隆音色库里的一条参考音频（`<root>/voices`）。
type VoiceFile struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	DurationMS uint64 `json:"duration_ms"`
	CreatedAt  string `json:"created_at"`
}

// VoicesResponse 是 GET /api/voices 的返回。
type VoicesResponse struct {
	Voices []VoiceFile `json:"voices"`
	Dir    string      `json:"dir"`
}

// Event 是日志/进度事件，只有日志字段用得上。
type Event struct {
	Type    string         `json:"type"`
	Ts      uint64         `json:"ts"`
	Source  string         `json:"source"`
	Level   string         `json:"level"`
	Message string         `json:"message"`
	Model   string         `json:"model"`
	State   string         `json:"state"`
	Stage   string         `json:"stage"`
	Percent *float64       `json:"percent"`
	Bytes   *ProgressBytes `json:"bytes"`
}

// ------------------------------------------------------------------ 客户端

// client 是访问本地 tts-server 的最小封装。
type client struct {
	base string
	hc   *http.Client
}

func newClient(base string) *client {
	return &client{base: strings.TrimRight(base, "/"), hc: &http.Client{Timeout: 30 * time.Second}}
}

func (c *client) do(ctx context.Context, method, path string, body, out any, timeout time.Duration) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	reqCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &failure) == nil && failure.Error != "" {
			return errors.New(failure.Error)
		}
		return fmt.Errorf("%s %s -> HTTP %d", method, path, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("解析响应失败: %w", err)
	}
	return nil
}

// ping 判断后端是否已经起来。
func (c *client) ping(ctx context.Context) bool {
	var out struct {
		OK bool `json:"ok"`
	}
	err := c.do(ctx, http.MethodGet, "/api/health", nil, &out, 2*time.Second)
	return err == nil && out.OK
}
