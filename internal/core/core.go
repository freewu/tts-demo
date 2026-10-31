// Package core 是门面：模型列表 / 环境准备 / 模型切换 / 合成。
package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tts "github.com/bluefrog/tts-manager"
	"github.com/bluefrog/tts-manager/internal/events"
	"github.com/bluefrog/tts-manager/internal/gpu"
	"github.com/bluefrog/tts-manager/internal/history"
	"github.com/bluefrog/tts-manager/internal/hub"
	"github.com/bluefrog/tts-manager/internal/models"
	"github.com/bluefrog/tts-manager/internal/paths"
	"github.com/bluefrog/tts-manager/internal/pyenv"
	"github.com/bluefrog/tts-manager/internal/pythons"
	"github.com/bluefrog/tts-manager/internal/voices"
	"github.com/bluefrog/tts-manager/internal/worker"
)

func nowMS() uint64 { return uint64(time.Now().UnixMilli()) }

// HumanBytes 是人读的字节数（1.2 GiB 这种）。
func HumanBytes(n uint64) string {
	units := [5]string{"B", "KiB", "MiB", "GiB", "TiB"}
	value := float64(n)
	idx := 0
	for value >= 1024 && idx < len(units)-1 {
		value /= 1024
		idx++
	}
	if idx == 0 {
		return fmt.Sprintf("%d %s", n, units[idx])
	}
	return fmt.Sprintf("%.1f %s", value, units[idx])
}

// ProgressState 是 worker 上报的实时进度（下载 / 加载），只在内存里。
type ProgressState struct {
	Stage     string                `json:"stage"`
	Percent   *float64              `json:"percent,omitempty"`
	Message   *string               `json:"message,omitempty"`
	Bytes     *events.ProgressBytes `json:"bytes,omitempty"`
	UpdatedAt uint64                `json:"updated_at"`
}

// WeightsStatus 是权重下载状态：磁盘扫描 + 完成标记合成出来的结论。
type WeightsStatus struct {
	// State 是 missing | partial | downloading | ready。
	State           string `json:"state"`
	DownloadedBytes uint64 `json:"downloaded_bytes"`
	TotalBytes      uint64 `json:"total_bytes"`
	FilesDone       uint32 `json:"files_done"`
	FilesTotal      uint32 `json:"files_total"`
	// File 是当前正在下的文件，以及它自己的进度（"3/12 · model-00001 · 42%"）。
	File           *string  `json:"file,omitempty"`
	FileBytes      uint64   `json:"file_bytes"`
	FileTotalBytes uint64   `json:"file_total_bytes"`
	Percent        *float64 `json:"percent,omitempty"`
	Message        *string  `json:"message,omitempty"`
	UpdatedAt      uint64   `json:"updated_at"`
}

// Ready 表示权重已完整下载。
func (w WeightsStatus) Ready() bool { return w.State == "ready" }

// Describe 给出「已下载 1.2 GiB / 2.8 GiB（42%）」这类描述，出错时给用户看。
func (w WeightsStatus) Describe() string {
	if w.Ready() {
		if w.DownloadedBytes == 0 {
			return "权重已就绪"
		}
		return fmt.Sprintf("权重已就绪（%s）", HumanBytes(w.DownloadedBytes))
	}
	if w.State == "missing" {
		if w.TotalBytes == 0 {
			return "权重尚未下载"
		}
		return fmt.Sprintf("权重尚未下载（约 %s）", HumanBytes(w.TotalBytes))
	}
	var text string
	if w.TotalBytes == 0 {
		text = "已下载 " + HumanBytes(w.DownloadedBytes)
	} else {
		text = fmt.Sprintf("已下载 %s / %s", HumanBytes(w.DownloadedBytes), HumanBytes(w.TotalBytes))
	}
	if w.Percent != nil {
		text += fmt.Sprintf("（%.0f%%）", *w.Percent)
	}
	if w.Message != nil {
		text += "，" + *w.Message
	}
	return text
}

// NotReadyError 表示模型还没准备好（权重没下完 / 依赖没装），对应 HTTP 409。
type NotReadyError struct {
	Model   string
	Message string
}

func (e *NotReadyError) Error() string { return e.Message }

// ErrInvalidInput 表示用户给的参数不合法（比如给不能克隆的模型塞参考音频），
// 对应 HTTP 400。用 %w 包一层细节，界面直接显示整句话。
var ErrInvalidInput = errors.New("请求参数有误")

// UnknownModelError 表示 id 不在清单里，对应 HTTP 404（而不是 500）。
type UnknownModelError struct {
	ID string
}

func (e *UnknownModelError) Error() string { return "未知模型: " + e.ID }

// ReadyMarker 是下载完成标记（写在 `$TTS_HOME/models/state/<id>/ready.json`）。
type ReadyMarker struct {
	Repo     string  `json:"repo"`
	Revision *string `json:"revision,omitempty"`
	Bytes    uint64  `json:"bytes"`
	Files    uint32  `json:"files"`
	At       uint64  `json:"at"`
}

// ModelRuntime 是一个模型的运行状态。
type ModelRuntime struct {
	// State 是 idle | preparing | ready | running | error。
	State     string         `json:"state"`
	Message   *string        `json:"message"`
	UpdatedAt uint64         `json:"updated_at"`
	Voices    []string       `json:"voices"`
	Progress  *ProgressState `json:"progress,omitempty"`
}

func newRuntime() ModelRuntime {
	return ModelRuntime{State: "idle", UpdatedAt: nowMS(), Voices: []string{}}
}

// Downloading 返回正在进行的下载进度（UI 据此显示进度条）。
func (r ModelRuntime) Downloading() *ProgressState {
	if r.Progress != nil && r.Progress.Stage == "download" {
		return r.Progress
	}
	return nil
}

// ModelInfo 是模型列表里的一项。
type ModelInfo struct {
	models.ModelSpec
	Runtime       ModelRuntime  `json:"runtime"`
	Active        bool          `json:"active"`
	Installed     bool          `json:"installed"`
	WeightsCached bool          `json:"weights_cached"`
	Weights       WeightsStatus `json:"weights"`
	Hub           *hub.RepoInfo `json:"hub"`
	// Usable 表示本机能不能跑这个模型（false 时 BlockedReason 说明原因）。
	Usable bool `json:"usable"`
	// BlockedReason 是「本机跑不了」的人话解释（例如没有 NVIDIA 显卡）。
	BlockedReason string `json:"blocked_reason,omitempty"`
}

// synthLock 取（必要时新建）某个模型的合成锁。
func (c *Core) synthLock(id string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.synthLocks == nil {
		c.synthLocks = map[string]*sync.Mutex{}
	}
	mu, ok := c.synthLocks[id]
	if !ok {
		mu = &sync.Mutex{}
		c.synthLocks[id] = mu
	}
	return mu
}

// SynthRequest 是一次合成请求。
type SynthRequest struct {
	Model string  `json:"model"`
	Text  string  `json:"text"`
	Voice *string `json:"voice,omitempty"`
	Speed float32 `json:"speed"`
	// RefAudio 是克隆音色的参考音频：参考音频库里的 id（文件名），
	// 也可以直接给本机绝对路径（桌面壳粘贴路径时用）。
	RefAudio string `json:"ref_audio,omitempty"`
	// RefText 是参考音频对应的文字（Breeze / Qwen3-TTS 克隆要用，其它引擎忽略）。
	RefText string          `json:"ref_text,omitempty"`
	Extra   json.RawMessage `json:"extra,omitempty"`
}

// SynthResponse 是一次合成的结果。
type SynthResponse struct {
	Model      string          `json:"model"`
	Voice      *string         `json:"voice"`
	AudioPath  string          `json:"audio_path"`
	AudioURL   string          `json:"audio_url"`
	SampleRate uint32          `json:"sample_rate"`
	Duration   uint64          `json:"duration_ms"`
	Meta       json.RawMessage `json:"meta"`
}

// Core 是运行期门面。
type Core struct {
	Paths   *paths.Paths
	Catalog *models.Catalog
	Env     *pyenv.Env
	Pythons *pythons.Manager
	Events  *events.EventBus
	Hub     *hub.Client
	// Voices 是克隆音色的参考音频库（<root>/voices）。
	Voices *voices.Store

	// envMu 保护 envs / activeGroup / groupLocks；envs 是各专用环境的句柄。
	envMu       sync.Mutex
	envs        map[string]*pyenv.Env
	activeGroup string
	groupLocks  map[string]*sync.Mutex

	mu        sync.Mutex
	jobs      *jobStore
	workers   map[string]*worker.Worker
	runtime   map[string]*ModelRuntime
	hubCache  map[string]*hub.RepoInfo
	active    []string
	preparing map[string]bool

	// synthFn 是异步任务的真正执行体；nil 就用 c.Synthesize。
	// 只有测试会替换它（不然排队一个任务就要起 python 进程）。
	synthFn func(SynthRequest) (SynthResponse, error)

	// synthLocks 每个模型一把：一个 worker 只有一个进程，
	// 并发的合成请求只能排队（python 侧本来也是顺序读 stdin）。
	// 顺带挡住「两个请求同时发现 worker 没就绪，各起一个进程」。
	synthLocks map[string]*sync.Mutex

	installMu sync.Mutex
}

// Init 用默认目录初始化。
func Init() (*Core, error) { return InitWith(nil) }

// InitWith 用指定根目录（nil 表示自动推导）初始化。
func InitWith(root *string) (*Core, error) {
	var (
		p   *paths.Paths
		err error
	)
	if root != nil {
		p, err = paths.WithRoot(*root)
	} else {
		p, err = paths.Resolve()
	}
	if err != nil {
		return nil, err
	}

	_, _ = tts.EnsurePythonAssets(p.PythonDir())

	// 首次运行把默认清单复制到用户目录，方便编辑；
	// 已经存在且没人改过时，跟着内置清单一起升级（改过的保持原样）。
	if err := models.SyncUserCopy(p.ConfigFile(), tts.DefaultCatalog); err != nil {
		_ = err // 副本写不进去不影响启动：内置清单总是可用的
	}

	catalog, err := models.Load(p, tts.DefaultCatalog)
	if err != nil {
		return nil, err
	}

	pythonDir := tts.ResolvePythonDir(p.RuntimeDir())
	env := pyenv.New(pythonDir, p.VenvDir())
	python := pythons.New(p)
	// 应用内选择的基础解释器优先于系统自动探测
	selected := python.Selected()
	env.SetBase(selected)
	bus := events.Default()
	// 事件同时落一份到 logs/yyyy-mm-dd.log：出问题时用户能直接把那天的文件发过来
	sink, sinkErr := events.NewFileSink(p.LogsDir())
	if sinkErr != nil {
		bus.Warn("core", "日志文件写不了："+sinkErr.Error())
	} else {
		bus.SetSink(sink)
	}

	bus.Info("core", "数据目录："+p.Root)
	if sinkErr == nil {
		bus.Info("core", "日志文件："+sink.File(time.Now()))
	}
	bus.Info("core", "模型清单来源："+strings.Join(catalog.Sources(), " -> "))
	if models.UserCopyLags(p.ConfigFile(), tts.DefaultCatalog) {
		// 老版本写的副本没摘要头，没法自动判断是否被改过；提一句，别让人被旧清单困住
		bus.Warn("core", "用户目录的模型清单和内置版本不一致（可能是旧版本写的）："+p.ConfigFile()+"；删掉它就会重新生成")
	}
	if selected != nil {
		bus.Info("core", "基础解释器（应用选择）："+*selected)
	} else {
		bus.Info("core", "基础解释器：自动探测系统 python")
	}

	c := &Core{
		Paths:      p,
		Catalog:    catalog,
		Env:        env,
		envs:       map[string]*pyenv.Env{},
		groupLocks: map[string]*sync.Mutex{},
		Pythons:    python,
		Events:     bus,
		Hub:        hub.New(os.Getenv("HF_ENDPOINT")),
		Voices:     voices.New(p.VoicesDir()),
		jobs:       newJobStore(),
		synthLocks: map[string]*sync.Mutex{},
		workers:    map[string]*worker.Worker{},
		runtime:    map[string]*ModelRuntime{},
		hubCache:   map[string]*hub.RepoInfo{},
		preparing:  map[string]bool{},
	}

	// 上次退出时激活的是哪个环境组：读回来，免得重启后模型全变「不可用」
	c.activeGroup = c.loadActiveGroup()
	if c.activeGroup != "" {
		bus.Info("env", "激活的环境组："+c.groupLabel(c.activeGroup)+"（venv: "+p.VenvDirFor(c.activeGroup)+"）")
	}
	// 上次启用了哪些模型：也读回来，不然每次重启都要把它们重新点一遍「启用」
	c.loadEnabled()

	// 订阅事件总线：把 worker 上报的进度写进 runtime，并把结束态清干净
	stream, cancel := bus.Subscribe()
	go func() {
		defer cancel()
		for ev := range stream {
			switch ev.Type {
			case events.TypeProgress:
				c.noteProgress(ev.Source, ev.Stage, ev.Percent, ev.Message, ev.Bytes, uint64(ev.Ts))
			case events.TypeStatus:
				if ev.State == "ready" || ev.State == "error" || ev.State == "idle" {
					c.clearProgress(ev.Model)
				}
			}
		}
	}()

	// 后台预热 Hub 元数据，避免首次 /api/models 被网络阻塞
	if os.Getenv("TTS_NO_PREWARM") == "" {
		go func() {
			for _, spec := range c.Catalog.All() {
				if !spec.Probe || strings.TrimSpace(spec.Repo) == "" {
					continue
				}
				info := c.HubInfo(spec.Repo, true)
				if info == nil {
					continue
				}
				if info.Exists {
					bus.Info("hub", fmt.Sprintf("%s 可达：%d 个文件，%s（端点 %s）",
						spec.Repo, len(info.Files), info.StructureHint(), info.Endpoint))
				} else {
					bus.Warn("hub", fmt.Sprintf("%s 探测失败：%s（端点 %s；可用 HF_ENDPOINT 指定镜像）",
						spec.Repo, deref(info.Error, "未知原因"), info.Endpoint))
				}
			}
		}()
	}

	return c, nil
}

// Spec 按 id 查模型。
func (c *Core) Spec(id string) (models.ModelSpec, error) {
	spec, ok := c.Catalog.Get(id)
	if !ok {
		return models.ModelSpec{}, &UnknownModelError{ID: id}
	}
	return spec, nil
}

func (c *Core) setState(id, state string, message *string) {
	c.mu.Lock()
	entry, ok := c.runtime[id]
	if !ok {
		entry = &ModelRuntime{Voices: []string{}}
		c.runtime[id] = entry
	}
	entry.State = state
	entry.Message = message
	entry.UpdatedAt = nowMS()
	c.mu.Unlock()

	c.Events.Status(id, state, message)
}

// StateOf 返回模型运行状态。
func (c *Core) StateOf(id string) ModelRuntime {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.runtime[id]
	if !ok {
		return newRuntime()
	}
	out := *entry
	out.Voices = append([]string{}, entry.Voices...)
	return out
}

// ActiveModels 返回已启用的模型（按启用顺序）。
func (c *Core) ActiveModels() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.active...)
}

// ActiveModel 是第一个启用的模型，给「当前用哪个」的旧调用方。
func (c *Core) ActiveModel() *string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.active) == 0 {
		return nil
	}
	first := c.active[0]
	return &first
}

// IsActive 表示模型已启用。
func (c *Core) IsActive(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, item := range c.active {
		if item == id {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------ python 版本管理

// PythonReport 返回解释器清单 + 已托管版本（refresh 会重新探测）。
func (c *Core) PythonReport(refresh bool) pythons.Report {
	return c.Pythons.Report(refresh)
}

// PythonAvailableVersions 返回可下载的版本列表（走 GitHub，可能较慢或失败）。
func (c *Core) PythonAvailableVersions() ([]string, error) {
	return c.Pythons.AvailableVersions(c.Events)
}

// PythonInstall 下载并安装一个由应用托管的 python 版本。
func (c *Core) PythonInstall(version string) (string, error) {
	return c.Pythons.Install(version, c.Events)
}

// PythonRemove 删除某个托管版本。
func (c *Core) PythonRemove(version string) error {
	if err := c.Pythons.Remove(version, c.Events); err != nil {
		return err
	}
	c.Env.SetBase(c.Pythons.Selected())
	return nil
}

// PythonSelect 切换基础解释器；nil 表示回到系统自动探测。
func (c *Core) PythonSelect(base *string) error {
	var path *string
	if base != nil {
		trimmed := strings.TrimSpace(*base)
		if trimmed != "" {
			if info, err := os.Stat(trimmed); err != nil || info.IsDir() {
				return fmt.Errorf("解释器不存在：%s", trimmed)
			}
			path = &trimmed
		}
	}
	if err := c.Pythons.Select(path); err != nil {
		return err
	}
	c.setBaseAll(path)
	if path != nil {
		c.Events.Info("python", "已切换基础解释器为 "+*path)
	} else {
		c.Events.Info("python", "已切换为自动探测系统 python")
	}
	if c.Env.BaseMismatch() {
		c.Events.Warn("python", "venv 仍由旧解释器创建，如需生效请重建虚拟环境")
	}
	return nil
}

// PythonRecreate 用当前基础解释器重建 venv 并重装 worker。
func (c *Core) PythonRecreate(extras []string) error {
	c.installMu.Lock()
	defer c.installMu.Unlock()
	c.DeactivateAll()
	group := c.ActiveEnvGroup()
	if err := c.envFor(group).RecreateVenv(c.Events); err != nil {
		return err
	}
	var sources []string
	for _, spec := range c.Catalog.All() {
		if strings.TrimSpace(spec.Venv) != group {
			continue
		}
		if dir := c.sourceDir(spec); dir != "" {
			if _, err := os.Stat(filepath.Join(dir, "pyproject.toml")); err == nil {
				sources = append(sources, dir)
			}
		}
	}
	return c.envFor(group).Install(c.Events, extras, sources...)
}

// EnvStatus 汇总**当前激活环境**的状态。
func (c *Core) EnvStatus() pyenv.EnvStatus {
	tool := "venv"
	if pyenv.DetectUv() != nil {
		tool = "uv"
	}
	return c.groupStatus(c.ActiveEnvGroup(), tool)
}

// ------------------------------------------------------------ 权重下载状态

// WeightsCached 表示权重是否已完整下载：只认「完成标记 + 缓存目录还在」。
func (c *Core) WeightsCached(spec models.ModelSpec) bool {
	return c.WeightsStatus(spec, nil, 0).Ready()
}

// localDir 返回模型直接指向的本地权重目录（不用下载）。
func localDir(spec models.ModelSpec) *string {
	raw, ok := spec.OptionsJSON()["local_dir"].(string)
	if !ok {
		return nil
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func (c *Core) marker(spec models.ModelSpec) *ReadyMarker {
	if strings.TrimSpace(spec.Repo) == "" {
		return nil
	}
	dir := spec.RepoCacheDir()
	if dir == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(c.Paths.HFHome(), dir)); err != nil {
		return nil
	}
	raw, err := os.ReadFile(c.Paths.ModelReadyMarker(spec.ID))
	if err != nil {
		return nil
	}
	var marker ReadyMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		return nil
	}
	if marker.Repo != spec.Repo {
		return nil
	}
	return &marker
}

func (c *Core) writeMarker(spec models.ModelSpec, bytes uint64, files uint32) {
	marker := ReadyMarker{Repo: spec.Repo, Bytes: bytes, Files: files, At: nowMS()}
	if revision, ok := spec.OptionsJSON()["revision"].(string); ok {
		marker.Revision = &revision
	}
	path := c.Paths.ModelReadyMarker(spec.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		c.Events.Warn(spec.ID, "创建就绪标记目录失败："+err.Error())
		return
	}
	raw, err := json.MarshalIndent(marker, "", "  ")
	if err != nil {
		c.Events.Warn(spec.ID, "序列化就绪标记失败："+err.Error())
		return
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		c.Events.Warn(spec.ID, "写入就绪标记失败："+err.Error())
	}
}

func (c *Core) removeMarker(id string) {
	_ = os.Remove(c.Paths.ModelReadyMarker(id))
}

// CacheBytes 扫描 HF 缓存：已下载字节（含 `.incomplete` 半截文件）与文件数。
func (c *Core) CacheBytes(spec models.ModelSpec) (uint64, uint32) {
	dir := spec.RepoCacheDir()
	if dir == "" {
		return 0, 0
	}
	root := filepath.Join(c.Paths.HFHome(), dir)

	var bytes uint64
	if entries, err := os.ReadDir(filepath.Join(root, "blobs")); err == nil {
		for _, entry := range entries {
			if info, err := entry.Info(); err == nil {
				bytes += uint64(info.Size())
			}
		}
	}

	var files uint32
	if entries, err := os.ReadDir(filepath.Join(root, "snapshots")); err == nil {
		for _, rev := range entries {
			if !rev.IsDir() {
				continue
			}
			if inner, err := os.ReadDir(filepath.Join(root, "snapshots", rev.Name())); err == nil {
				files += uint32(len(inner))
			}
		}
	}
	return bytes, files
}

// WeightsStatus 合成权重状态：完成标记 > 实时进度 > 磁盘扫描。
func (c *Core) WeightsStatus(spec models.ModelSpec, live *ProgressState, hubTotal uint64) WeightsStatus {
	if strings.TrimSpace(spec.Repo) == "" {
		percent := 100.0
		message := "无需下载权重"
		return WeightsStatus{State: "ready", Percent: &percent, Message: &message, UpdatedAt: nowMS()}
	}

	diskBytes, diskFiles := c.CacheBytes(spec)
	if dir := localDir(spec); dir != nil {
		percent := 100.0
		message := "使用本地权重目录 " + *dir
		return WeightsStatus{
			State:           "ready",
			DownloadedBytes: diskBytes,
			TotalBytes:      diskBytes,
			FilesDone:       diskFiles,
			FilesTotal:      diskFiles,
			Percent:         &percent,
			Message:         &message,
			UpdatedAt:       nowMS(),
		}
	}
	if marker := c.marker(spec); marker != nil {
		bytes := maxU64(diskBytes, marker.Bytes)
		files := diskFiles
		if marker.Files > files {
			files = marker.Files
		}
		percent := 100.0
		message := "权重已就绪"
		return WeightsStatus{
			State:           "ready",
			DownloadedBytes: bytes,
			TotalBytes:      bytes,
			FilesDone:       files,
			FilesTotal:      files,
			Percent:         &percent,
			Message:         &message,
			UpdatedAt:       marker.At,
		}
	}

	var liveBytes *events.ProgressBytes
	if live != nil {
		liveBytes = live.Bytes
	}
	downloaded := diskBytes
	if liveBytes != nil && liveBytes.Done > downloaded {
		downloaded = liveBytes.Done
	}
	// 体积优先信实时进度，其次信 Hub 元数据；都没有就显示“体积未知”
	total := hubTotal
	if liveBytes != nil && liveBytes.Total > 0 {
		total = liveBytes.Total
	}

	status := WeightsStatus{
		DownloadedBytes: downloaded,
		TotalBytes:      total,
		FilesDone:       diskFiles,
		UpdatedAt:       nowMS(),
	}
	if live != nil {
		status.State = "downloading"
		status.Message = live.Message
	} else if downloaded > 0 {
		status.State = "partial"
	} else {
		status.State = "missing"
	}
	if liveBytes != nil {
		status.FilesDone = maxU32(liveBytes.FilesDone, diskFiles)
		status.FilesTotal = liveBytes.FilesTotal
		status.File = liveBytes.File
		status.FileBytes = liveBytes.FileDone
		status.FileTotalBytes = liveBytes.FileTotal
	}
	if total > 0 {
		percent := float64(downloaded) / float64(total) * 100
		if percent > 100 {
			percent = 100
		}
		status.Percent = &percent
	}
	return status
}

func (c *Core) noteProgress(source, stage string, percent *float64, message *string, bytes *events.ProgressBytes, ts uint64) {
	if stage != "download" && stage != "load" {
		return
	}
	c.mu.Lock()
	entry, ok := c.runtime[source]
	if !ok {
		entry = &ModelRuntime{Voices: []string{}}
		c.runtime[source] = entry
	}
	progress := &ProgressState{Stage: stage, Percent: percent, Bytes: bytes, UpdatedAt: ts}
	if message != nil && *message != "" {
		progress.Message = message
	}
	entry.Progress = progress
	entry.UpdatedAt = ts
	c.mu.Unlock()
}

func (c *Core) clearProgress(id string) {
	c.mu.Lock()
	if entry, ok := c.runtime[id]; ok {
		entry.Progress = nil
	}
	c.mu.Unlock()
}

func (c *Core) extrasReady(status pyenv.EnvStatus, spec models.ModelSpec) bool {
	if !status.Ready {
		return false
	}
	for _, need := range spec.Extras {
		found := false
		for _, have := range status.Extras {
			if have == need {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// HubInfo 探测（并缓存）Hub 元数据。refresh=false 时只读缓存。
func (c *Core) HubInfo(repo string, refresh bool) *hub.RepoInfo {
	if strings.TrimSpace(repo) == "" {
		return nil
	}
	if !refresh {
		c.mu.Lock()
		cached := c.hubCache[repo]
		c.mu.Unlock()
		return cached
	}
	info, err := c.Hub.ModelInfo(repo)
	if err != nil {
		info = hub.Failure(repo, c.Hub.Endpoint(), err.Error())
	}
	c.mu.Lock()
	c.hubCache[repo] = info
	c.mu.Unlock()
	return info
}

// Models 返回模型列表。
func (c *Core) Models(refreshHub bool) []ModelInfo {
	// 每组的环境状态各算一次：激活的那组精细探测，其余用粗状态（别为没激活的
	// 环境起 python 进程）。模型多的时候这是列表里唯一有点慢的地方。
	tool := "venv"
	if pyenv.DetectUv() != nil {
		tool = "uv"
	}
	statuses := map[string]pyenv.EnvStatus{}
	statusOf := func(group string) pyenv.EnvStatus {
		if got, ok := statuses[group]; ok {
			return got
		}
		got := c.groupStatus(group, tool)
		statuses[group] = got
		return got
	}
	// GPU 探测跟模型无关，整份列表只探一次（它内部有自己的缓存，但每次也要
	// 几十毫秒，9 个模型乘起来就是列表刷新的主要开销）
	accel := c.GPU(false)
	out := make([]ModelInfo, 0, len(c.Catalog.All()))
	for _, spec := range c.Catalog.All() {
		if spec.Hidden {
			// 自测用的占位模型：按 id 还能调，但界面上不占位置
			continue
		}
		var info *hub.RepoInfo
		if spec.Probe {
			info = c.HubInfo(spec.Repo, refreshHub)
		}
		runtime := c.StateOf(spec.ID)

		c.mu.Lock()
		if w, ok := c.workers[spec.ID]; ok && w.Alive() {
			snap := w.Snapshot()
			if snap.Ready {
				runtime.State = "running"
			} else {
				runtime.State = "preparing"
			}
			runtime.Voices = snap.Voices
		}
		c.mu.Unlock()

		hubTotal := uint64(0)
		if info != nil {
			hubTotal = info.TotalBytes
		}
		weights := c.WeightsStatus(spec, runtime.Downloading(), hubTotal)
		blocked, why := blockedByGPU(spec, accel)
		if !blocked {
			// engine = "external" 的模型（Fish / IndexTTS）本应用根本不跑，
			// 列表里就把按钮禁掉，别让用户以为点「下载」有用
			if err := blockedByEngine(spec); err != nil {
				blocked, why = true, err.Error()
			} else if err := c.blockedByVenv(spec); err != nil {
				blocked, why = true, err.Error()
			}
		}
		out = append(out, ModelInfo{
			ModelSpec:     spec,
			Runtime:       runtime,
			Active:        c.IsActive(spec.ID),
			Installed:     c.extrasReady(statusOf(spec.Venv), spec) && weights.Ready(),
			WeightsCached: weights.Ready(),
			Weights:       weights,
			Hub:           info,
			Usable:        !blocked,
			BlockedReason: why,
		})
	}
	return out
}

// GPU 返回本机 CUDA 探测结果（带缓存，refresh 强制重探）。
//
// 探测本身要起子进程（venv python 里 import torch 大概几百毫秒），所以只在
// 用户点「下载 / 启用」和刷模型列表时用，别放进合成热路径。
func (c *Core) GPU(refresh bool) gpu.Info {
	venvPython := ""
	if status := c.EnvStatus(); status.VenvPython != nil {
		venvPython = *status.VenvPython
	}
	return gpu.Probe(venvPython, refresh)
}

// checkUsable 挡住「本机根本跑不了」的模型：宁可在点按钮的时候就说清楚，
// 也别让用户先下 10 GB 权重、装几个 GB 依赖，最后在 load 阶段炸。
func (c *Core) checkUsable(spec models.ModelSpec) error {
	if err := blockedByEngine(spec); err != nil {
		return err
	}
	// 专用环境和别的模型互斥：激活 IndexTTS 2 时共享环境里的模型一律不能用
	if err := c.blockedByVenv(spec); err != nil {
		return err
	}
	if blocked, why := blockedByGPU(spec, c.GPU(false)); blocked {
		return fmt.Errorf("%s 在本机跑不了：%s", spec.Name, why)
	}
	return nil
}

// blockedByEngine 挡住 engine = "external" 的模型（Fish Speech S2 Pro、IndexTTS 2）。
//
// 这些模型必须用官方仓库单独跑（SGLang / 旧版 torch / python < 3.12），
// 塞不进这里共用的 venv。清单里只登记元数据 + options.hint（官方命令），
// 所以在点「下载」的第一秒就拒绝，别浪费几十 GB 流量和磁盘。
func blockedByEngine(spec models.ModelSpec) error {
	if spec.Engine != "external" {
		return nil
	}
	hint, _ := spec.Options["hint"].(string)
	docs, _ := spec.Options["docs"].(string)
	var b strings.Builder
	fmt.Fprintf(&b, "%s 没有内置引擎：这个模型需要用官方代码单独跑，本应用不能下载/启用。", spec.Name)
	if hint != "" {
		b.WriteString("\n" + hint)
	}
	if docs != "" {
		b.WriteString("\n官方说明：" + docs)
	}
	b.WriteString("\n想看其它模型能不能跑，可以换 kokoro-82m / chattts / xtts-v2 / edge-tts。")
	return errors.New(b.String())
}

// blockedByGPU 判断一条模型是否被「没有 CUDA」挡住。
// 探测不确定（Known=false）时一律放行——宁可让用户试，也不误报。
func blockedByGPU(spec models.ModelSpec, info gpu.Info) (bool, string) {
	if !spec.RequiresGPU || info.Available || !info.Known {
		return false, ""
	}
	reason := info.Reason
	if reason == "" {
		reason = "没有检测到可用的 CUDA 设备"
	}
	return true, reason + "。这个模型必须用 NVIDIA 显卡，本机跑不了；想听声音可以换 xtts-v2 / kokoro / chattts / edge-tts 这类能跑 CPU 的模型。"
}

// Model 返回单个模型的详情。
func (c *Core) Model(id string) (ModelInfo, error) {
	for _, info := range c.Models(false) {
		if info.ID == id {
			return info, nil
		}
	}
	return ModelInfo{}, fmt.Errorf("未知模型: %s", id)
}

// SetupEnv 安装 python 依赖（modelID 为空时安装所有模型的 extras）。
func (c *Core) SetupEnv(modelID *string) error {
	group := ""
	var sources []string
	if modelID != nil {
		spec, err := c.Spec(*modelID)
		if err != nil {
			return err
		}
		if err := c.blockedByVenv(spec); err != nil {
			return err
		}
		group = spec.Venv
		// 官方仓库源码要一起装进这组的 venv（IndexTTS 2 的依赖是它自己声明的）
		if dir := c.sourceDir(spec); dir != "" {
			if _, err := os.Stat(filepath.Join(dir, "pyproject.toml")); err == nil {
				sources = append(sources, dir)
			}
		}
	}

	// 同一个 venv 不能并发 pip，只能排队；排队时给条日志，否则用户会以为卡住了
	lock := c.groupLock(group)
	if !lock.TryLock() {
		c.Events.Env("waiting", "另一个安装任务正在跑（同一个 venv 不能并发安装），排队等待…")
		lock.Lock()
	}
	defer lock.Unlock()

	var extras []string
	if modelID != nil {
		spec, err := c.Spec(*modelID)
		if err != nil {
			return err
		}
		extras = append([]string{}, spec.Extras...)
	} else {
		for _, spec := range c.Catalog.All() {
			for _, extra := range spec.Extras {
				if !contains(extras, extra) {
					extras = append(extras, extra)
				}
			}
		}
	}

	if len(sources) > 0 {
		c.Events.Env("installing", fmt.Sprintf("准备 python 环境（extras: %v；官方源码: %s）", extras, strings.Join(sources, ", ")))
	} else {
		c.Events.Env("installing", fmt.Sprintf("准备 python 环境（extras: %v）", extras))
	}
	err := c.envFor(group).Install(c.Events, extras, sources...)
	if err == nil {
		c.Events.Env("ready", "python 环境准备完成")
	} else {
		c.Events.Env("error", "python 环境准备失败: "+err.Error())
	}
	return err
}

// Prepare 准备一个模型：安装依赖 + 可选地预下载权重。
func (c *Core) Prepare(id string) error {
	spec, err := c.Spec(id)
	if err != nil {
		return err
	}

	if err := c.checkUsable(spec); err != nil {
		return err
	}

	c.mu.Lock()
	if c.preparing[id] {
		c.mu.Unlock()
		return fmt.Errorf("%s 正在准备中，进度见「日志」", id)
	}
	c.preparing[id] = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.preparing, id)
		c.mu.Unlock()
	}()

	c.clearProgress(id)
	started := "开始准备"
	c.setState(id, "preparing", &started)

	// 要跑官方仓库代码的模型（IndexTTS 2）：先把源码取到本地，pip 才有东西可装
	if err := c.ensureSource(spec); err != nil {
		message := "源码准备失败: " + err.Error()
		c.setState(id, "error", &message)
		return fmt.Errorf("%s", message)
	}

	if err := c.SetupEnv(&id); err != nil {
		message := "依赖安装失败: " + err.Error()
		c.setState(id, "error", &message)
		return fmt.Errorf("%s", message)
	}

	if strings.TrimSpace(spec.Repo) == "" {
		message := "无需下载权重"
		c.setState(id, "ready", &message)
		return nil
	}

	if c.WeightsCached(spec) {
		bytes, _ := c.CacheBytes(spec)
		message := fmt.Sprintf("依赖已就绪，权重已下载（%s）", HumanBytes(bytes))
		c.setState(id, "ready", &message)
		return nil
	}

	if spec.Probe {
		info := c.HubInfo(spec.Repo, true)
		if info != nil && info.Exists {
			c.Events.Info(id, fmt.Sprintf("Hub 仓库可达：%s（%s，%d 个文件，%s，端点 %s）",
				spec.Repo, deref(info.PipelineTag, "未知任务"), len(info.Files), info.StructureHint(), info.Endpoint))
		} else if info != nil {
			c.Events.Warn(id, fmt.Sprintf("Hub 探测失败：%s（端点 %s；可用 HF_ENDPOINT 指定镜像）",
				deref(info.Error, "未知原因"), info.Endpoint))
		}
	}

	// 用 worker 的 prefetch 命令下载权重，成功后立即退出释放内存
	downloading := "下载权重"
	c.setState(id, "preparing", &downloading)
	endpoint := c.Hub.Endpoint()
	w, err := worker.Spawn(spec, c.envFor(spec.Venv), c.Paths, c.Events, endpoint)
	if err != nil {
		message := "启动 worker 失败: " + err.Error()
		c.setState(id, "error", &message)
		return fmt.Errorf("%s", message)
	}
	_, prefetchErr := w.Prefetch()
	w.Shutdown()

	if prefetchErr != nil {
		c.removeMarker(id)
		message := "权重准备失败: " + prefetchErr.Error()
		c.setState(id, "error", &message)
		return fmt.Errorf("%s", message)
	}

	bytes, files := c.CacheBytes(spec)
	c.writeMarker(spec, bytes, files)
	c.clearProgress(id)
	message := fmt.Sprintf("权重就绪（%s）", HumanBytes(bytes))
	c.setState(id, "ready", &message)
	return nil
}

// Activate 启用一个模型：加载它的 worker。已启用的模型互不影响，可以同时开着。
func (c *Core) Activate(id string) (ModelRuntime, error) {
	if c.IsActive(id) {
		c.mu.Lock()
		w, ok := c.workers[id]
		c.mu.Unlock()
		if ok && w.Alive() && w.Snapshot().Ready {
			return c.StateOf(id), nil
		}
	}

	spec, err := c.Spec(id)
	if err != nil {
		return ModelRuntime{}, err
	}

	if err := c.checkUsable(spec); err != nil {
		return ModelRuntime{}, err
	}

	// 权重没下载完就不许激活：否则 worker 会在 load 阶段偷偷下载，
	// 用户看不到进度，失败信息也难懂。
	// 这里不探测 Hub：激活路径不该被网络拖住，体积信息用缓存里的那份
	runtime := c.StateOf(id)
	var live *ProgressState
	if runtime.Progress != nil && runtime.Progress.Stage == "download" {
		live = runtime.Progress
	}
	weights := c.WeightsStatus(spec, live, 0)
	if !weights.Ready() {
		action := "下载"
		if weights.State == "partial" {
			action = "继续下载"
		}
		return ModelRuntime{}, &NotReadyError{
			Model: spec.ID,
			Message: fmt.Sprintf("%s 还不能激活：%s。先在「模型」页点「%s」把权重下完。",
				spec.Name, weights.Describe(), action),
		}
	}

	// 依赖也必须先准备好
	env := c.EnvStatus()
	if !c.extrasReady(env, spec) {
		missing := []string{}
		for _, need := range spec.Extras {
			if !contains(env.Extras, need) {
				missing = append(missing, need)
			}
		}
		message := fmt.Sprintf("%s 还不能激活：缺少 python 依赖 %v，先在「模型」页点「下载」。", spec.Name, missing)
		if !env.Ready {
			message = fmt.Sprintf("%s 还不能激活：python 环境还没准备好，先在「模型」页点「下载」（会顺手建 venv 并装依赖）。", spec.Name)
		}
		return ModelRuntime{}, &NotReadyError{Model: spec.ID, Message: message}
	}

	loading := "加载模型"
	c.setState(id, "preparing", &loading)
	w, err := worker.Spawn(spec, c.envFor(spec.Venv), c.Paths, c.Events, c.Hub.Endpoint())
	if err != nil {
		message := "启动 worker 失败: " + err.Error()
		c.setState(id, "error", &message)
		return ModelRuntime{}, fmt.Errorf("%s", message)
	}

	value, loadErr := w.Load()
	if loadErr != nil {
		w.Shutdown()
		message := "模型加载失败: " + loadErr.Error()
		c.setState(id, "error", &message)
		return ModelRuntime{}, fmt.Errorf("%s", message)
	}

	voices := []string{}
	if list, ok := value["voices"].([]any); ok {
		for _, item := range list {
			if text, ok := item.(string); ok {
				voices = append(voices, text)
			}
		}
	}

	c.mu.Lock()
	entry, ok := c.runtime[id]
	if !ok {
		entry = &ModelRuntime{}
		c.runtime[id] = entry
	}
	if len(voices) > 0 {
		entry.Voices = voices
	}
	entry.UpdatedAt = nowMS()
	if !contains(c.active, id) {
		c.active = append(c.active, id)
	}
	c.workers[id] = w
	c.mu.Unlock()

	active := "已激活"
	c.setState(id, "running", &active)
	c.persistEnabled()
	return c.StateOf(id), nil
}

// Deactivate 禁用一个模型。
func (c *Core) Deactivate(id string) error {
	c.mu.Lock()
	w, ok := c.workers[id]
	delete(c.workers, id)
	kept := c.active[:0]
	for _, item := range c.active {
		if item != id {
			kept = append(kept, item)
		}
	}
	c.active = kept
	c.mu.Unlock()

	if ok && w != nil {
		w.Shutdown()
	}
	message := "已禁用"
	c.setState(id, "idle", &message)
	c.persistEnabled()
	return nil
}

// DeactivateAll 把所有 worker 停掉，但**保留**启用列表。
//
// 内部用（切环境组 / 重建 venv）：这些场景模型需要从新的 venv 重新加载，
// 但用户的「启用」意图没变，切回来不该再点一遍。真正想全部取消用 DisableAll。
func (c *Core) DeactivateAll() {
	c.mu.Lock()
	workers := c.workers
	c.workers = map[string]*worker.Worker{}
	enabled := map[string]bool{}
	for _, id := range c.active {
		enabled[id] = true
	}
	c.mu.Unlock()

	for id, w := range workers {
		w.Shutdown()
		message := "已卸载（下次合成时会自动加载）"
		if !enabled[id] {
			message = "已禁用"
		}
		c.setState(id, "idle", &message)
	}
}

// DisableAll 是「全部禁用」：连记住的启用列表一起清掉（`POST /api/deactivate-all`）。
func (c *Core) DisableAll() {
	c.DeactivateAll()
	c.mu.Lock()
	c.active = nil
	c.mu.Unlock()
	c.persistEnabled()
}

// Synthesize 合成一段语音。
// validateSynth 是同步 / 异步两条合成入口共用的前置校验。
//
// 参数校验必须在激活之前做完：不能克隆的模型给了 ref_audio 是纯参数错误，
// 不该为了报这个错去下载/加载模型。
func (c *Core) validateSynth(req SynthRequest) (models.ModelSpec, error) {
	if strings.TrimSpace(req.Text) == "" {
		return models.ModelSpec{}, ErrInvalidInput
	}
	spec, err := c.Spec(req.Model)
	if err != nil {
		return models.ModelSpec{}, err
	}
	if _, err := c.synthExtra(spec, req); err != nil {
		return models.ModelSpec{}, err
	}
	return spec, nil
}

func (c *Core) Synthesize(req SynthRequest) (SynthResponse, error) {
	spec, err := c.validateSynth(req)
	if err != nil {
		return SynthResponse{}, err
	}

	// 同一个模型串行合成：worker 是单进程顺序处理请求的，
	// 并发进来只会互相堵住，还可能在「没就绪」时各起一个进程。
	lock := c.synthLock(spec.ID)
	lock.Lock()
	defer lock.Unlock()

	voice := req.Voice
	if voice == nil && len(spec.Voices) > 0 {
		first := spec.Voices[0].ID
		voice = &first
	}
	extra, err := c.synthExtra(spec, req)
	if err != nil {
		return SynthResponse{}, err
	}

	c.mu.Lock()
	w := c.workers[spec.ID]
	ready := w != nil && w.Alive() && w.Snapshot().Ready
	c.mu.Unlock()
	if !ready {
		if _, err := c.Activate(spec.ID); err != nil {
			return SynthResponse{}, err
		}
		c.mu.Lock()
		w = c.workers[spec.ID]
		c.mu.Unlock()
	}
	if w == nil {
		return SynthResponse{}, fmt.Errorf("模型未激活: %s", spec.ID)
	}

	speed := req.Speed
	if speed <= 0 {
		speed = 1
	}
	format := "wav"
	opts := worker.SynthOptions{
		Text:   req.Text,
		Voice:  voice,
		Speed:  speed,
		Format: &format,
		Extra:  extra,
	}

	running := "合成中"
	c.setState(spec.ID, "running", &running)

	result, err := w.Synthesize(opts)
	if err != nil {
		return SynthResponse{}, err
	}

	if _, err := os.Stat(result.AudioPath); err != nil {
		return SynthResponse{}, fmt.Errorf("worker 未生成音频文件: %s", result.AudioPath)
	}
	fileName := filepath.Base(result.AudioPath)

	back := "已激活"
	c.setState(spec.ID, "running", &back)

	text := req.Text
	sampleRate := result.SampleRate
	duration := result.Duration
	// 写不进 sidecar 不算合成失败：音频本身是好的
	if err := history.Record(result.AudioPath, history.Meta{
		Model:      &spec.ID,
		Voice:      voice,
		Text:       &text,
		SampleRate: &sampleRate,
		DurationMS: &duration,
	}); err != nil {
		c.Events.Warn("history", "生成记录写入失败："+err.Error())
	}

	meta := result.Meta
	if len(meta) == 0 {
		meta = json.RawMessage("{}")
	}
	return SynthResponse{
		Model:      spec.ID,
		Voice:      voice,
		AudioURL:   "/audio/" + fileName,
		AudioPath:  result.AudioPath,
		SampleRate: result.SampleRate,
		Duration:   result.Duration,
		Meta:       meta,
	}, nil
}

// synthExtra 把请求里的克隆参考音频换成绝对路径，并和 extra 合并。
//
// 只有清单里标了 `clone = true` 的模型才接受参考音频；路径既可以是
// 参考音频库里的一条（文件名），也可以直接是本机绝对路径。
func (c *Core) synthExtra(spec models.ModelSpec, req SynthRequest) (json.RawMessage, error) {
	ref := strings.TrimSpace(req.RefAudio)
	refText := strings.TrimSpace(req.RefText)
	if ref == "" && refText != "" {
		return nil, fmt.Errorf("%w：给了参考文本却没有参考音频，克隆音色需要先选一段参考音频", ErrInvalidInput)
	}

	payload := map[string]any{}
	if len(req.Extra) > 0 {
		if err := json.Unmarshal(req.Extra, &payload); err != nil {
			return nil, fmt.Errorf("extra 不是合法 JSON: %w", err)
		}
	}
	if ref == "" {
		if len(req.Extra) > 0 {
			return req.Extra, nil
		}
		return nil, nil
	}

	if !spec.Clone {
		return nil, fmt.Errorf("%w：%s 不支持克隆音色，换个能克隆的模型（xtts-v2 / chattts / qwen3-tts / breeze-tts-2）", ErrInvalidInput, spec.Name)
	}
	path, err := c.resolveRefAudio(ref)
	if err != nil {
		return nil, fmt.Errorf("%w：%s", ErrInvalidInput, err)
	}
	payload["ref_audio"] = path
	if refText != "" {
		payload["ref_text"] = refText
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// resolveRefAudio 把「参考音频库里的 id」或「本机绝对路径」换成可用的绝对路径。
func (c *Core) resolveRefAudio(ref string) (string, error) {
	// 绝对路径 + 文件存在：直接放行（桌面壳粘贴路径就是这么用的）
	if filepath.IsAbs(ref) {
		if info, err := os.Stat(ref); err == nil && !info.IsDir() {
			return ref, nil
		}
		return "", fmt.Errorf("参考音频不存在：%s", ref)
	}
	if c.Voices == nil {
		return "", errors.New("参考音频目录没初始化")
	}
	return c.Voices.Resolve(ref)
}

// Voices 返回参考音频库（不存在时返回空列表，不报错）。
func (c *Core) ListVoices() ([]voices.Voice, error) {
	if c.Voices == nil {
		return []voices.Voice{}, nil
	}
	return c.Voices.List()
}

// SaveVoice 存一条上传的参考音频。
//
// 先落临时文件再走统一入库流程：非 wav（网页端选个 mp3 / m4a 很常见）
// 也要先转成 wav，跟桌面壳挑文件是同一条路。
func (c *Core) SaveVoice(name string, r io.Reader) (voices.Voice, error) {
	if c.Voices == nil {
		return voices.Voice{}, errors.New("参考音频目录没初始化")
	}
	ext := strings.ToLower(filepath.Ext(name))
	if !voices.Convertible(name) {
		return voices.Voice{}, fmt.Errorf("%w：不支持的格式 %q，请用 wav / mp3 / flac / ogg / m4a", voices.ErrBadInput, ext)
	}
	dir := ""
	if c.Paths != nil {
		dir = c.Paths.Root
	}
	tmp, err := os.CreateTemp(dir, "upload-*"+ext)
	if err != nil {
		return voices.Voice{}, fmt.Errorf("写入失败: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	// 卡住体积上限：多读一个字节就知道超没超
	written, err := io.Copy(tmp, io.LimitReader(r, voices.MaxBytes+1))
	tmp.Close()
	if err != nil {
		return voices.Voice{}, fmt.Errorf("读取上传内容失败: %w", err)
	}
	if written == 0 {
		return voices.Voice{}, fmt.Errorf("%w：上传的文件是空的", voices.ErrBadInput)
	}
	if written > voices.MaxBytes {
		return voices.Voice{}, fmt.Errorf("%w：体积超限（上限 %d MiB）", voices.ErrBadInput, voices.MaxBytes>>20)
	}
	return c.importVoiceFile(tmpPath, name)
}

// ImportVoice 把本机上已有的音频复制进库（不是 wav 的先转成 wav）。
func (c *Core) ImportVoice(path string) (voices.Voice, error) {
	if c.Voices == nil {
		return voices.Voice{}, errors.New("参考音频目录没初始化")
	}
	return c.importVoiceFile(path, "")
}

// VoicePath 把参考音频的 id 换成绝对路径（试听用；Resolve 会挡掉目录穿越）。
func (c *Core) VoicePath(id string) (string, error) {
	if c.Voices == nil {
		return "", errors.New("参考音频目录没初始化")
	}
	return c.Voices.Resolve(id)
}

// DeleteVoice 删掉一条参考音频。
func (c *Core) DeleteVoice(id string) error {
	if c.Voices == nil {
		return errors.New("参考音频目录没初始化")
	}
	if err := c.Voices.Delete(id); err != nil {
		return err
	}
	c.Events.Info("voices", "已删除参考音频："+id)
	return nil
}

// ---------------------------------------------------------------- 目录设置

// Layout 返回当前的目录布局（「设置」页）。
func (c *Core) Layout() paths.Layout { return c.Paths.Layout() }

// UpdateLayout 改目录。空字符串表示恢复默认值，nil 表示不改。
func (c *Core) UpdateLayout(modelsDir, outDir *string) (paths.Layout, error) {
	current := c.Layout()
	pick := func(given *string, now *string) *string {
		if given == nil {
			return now
		}
		trimmed := strings.TrimSpace(*given)
		if trimmed == "" {
			return nil
		}
		return &trimmed
	}
	saved, err := c.Paths.SetLayout(paths.Layout{
		ModelsDir: pick(modelsDir, current.ModelsDir),
		OutDir:    pick(outDir, current.OutDir),
	})
	if err != nil {
		return paths.Layout{}, err
	}
	c.Events.Info("settings", fmt.Sprintf("目录已更新：权重 %s，产物 %s", c.Paths.ModelsDir(), c.Paths.OutDir()))
	return saved, nil
}

// ---------------------------------------------------------------- 生成记录

// History 返回最近的生成记录（新的在前）。
func (c *Core) History(limit int) []history.Entry { return history.List(c.Paths, limit) }

// DeleteHistory 删掉一条生成记录。
func (c *Core) DeleteHistory(file string) error {
	if err := history.Remove(c.Paths, file); err != nil {
		return err
	}
	c.Events.Info("history", "已删除 "+file)
	return nil
}

// Info 是运行期信息（给 UI 的“关于”面板）。
func (c *Core) Info() map[string]any {
	describe := map[string]string{}
	for _, pair := range c.Paths.Describe() {
		describe[pair[0]] = pair[1]
	}
	return map[string]any{
		"version":        tts.Version,
		"catalogSources": c.Catalog.Sources(),
		"hfEndpoint":     c.Hub.Endpoint(),
		"paths":          describe,
		"active":         c.ActiveModels(),
	}
}

// ---------------------------------------------------------------- 小工具

func deref(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

func maxU64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

func maxU32(a, b uint32) uint32 {
	if a > b {
		return a
	}
	return b
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}
