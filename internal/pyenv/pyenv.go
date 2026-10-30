// Package pyenv 管理内置的 python 虚拟环境。
//
// 优先使用 `uv`（快 10~50 倍），没有 uv 时退回标准库 `venv` + `pip`。
// 虚拟环境位于 `$TTS_HOME/venv`，项目源码由 assets 解包到
// `$TTS_HOME/runtime/python` 并以 editable 模式安装。
package pyenv

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/bluefrog/tts-manager/internal/events"
	"github.com/bluefrog/tts-manager/internal/models"
	"github.com/bluefrog/tts-manager/internal/paths"
)

// moduleProbe 是需要在 venv 里探测的关键包 -> 对应模型 extras。
type moduleProbe struct {
	module string
	extra  string
}

var moduleProbes = []moduleProbe{
	{"torch", "hf"},
	{"transformers", "hf"},
	{"huggingface_hub", "hf"},
	{"soundfile", "hf"},
	{"numpy", "hf"},
	{"edge_tts", "edge"},
	{"onnxruntime", "onnx"},
	{"TTS", "coqui"},
	// breeze 组的关键包：qwen-tts（官方推理代码里的音频 tokenizer）
	{"qwen_tts", "breeze"},
	// kokoro / chattts / qwen-tts 各自独立的一组（CPU 可跑，谁都能装）。
	// 同一个模块可以出现多次，只为让「组」能被分别识别（qwen_tts 同时属于 breeze 和 qwen-tts）。
	{"kokoro", "kokoro"},
	{"ChatTTS", "chattts"},
	{"qwen_tts", "qwen-tts"},
}

// EnvStatus 是 python 虚拟环境的状态。
type EnvStatus struct {
	// Ready 表示 venv 建好且 `tts_worker` 可导入。
	Ready bool `json:"ready"`
	// Tool 是 `uv` 或 `venv`。
	Tool         string   `json:"tool"`
	SystemPython *string  `json:"system_python"`
	PythonVer    *string  `json:"python_version"`
	VenvPython   *string  `json:"venv_python"`
	Extras       []string `json:"extras"`
	Modules      []string `json:"modules"`
	// BasePython 是当前选择（或自动探测）到的基础解释器。
	BasePython *string `json:"base_python"`
	// VenvBase 是创建 venv 时用的基础解释器（记录在 venv 里）。
	VenvBase *string `json:"venv_base"`
	// BaseMismatch 表示选择变了但 venv 还是旧解释器。
	BaseMismatch bool   `json:"base_mismatch"`
	Message      string `json:"message"`
}

// Env 是一次进程内的 venv 句柄。
type Env struct {
	pythonDir string
	venvDir   string

	mu   sync.Mutex
	base *string
}

// New 建句柄。
func New(pythonDir, venvDir string) *Env {
	return &Env{pythonDir: pythonDir, venvDir: venvDir}
}

// SetBase 设置基础解释器（由 pythons 管理器读取的选择驱动）。
func (e *Env) SetBase(base *string) {
	e.mu.Lock()
	if base == nil {
		e.base = nil
	} else {
		value := *base
		e.base = &value
	}
	e.mu.Unlock()
}

// Base 返回当前选择的基础解释器。
func (e *Env) Base() *string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.base == nil {
		return nil
	}
	value := *e.base
	return &value
}

func (e *Env) baseLabel() string {
	if base := e.Base(); base != nil {
		return *base
	}
	return "auto"
}

func (e *Env) venvBaseFile() string { return filepath.Join(e.venvDir, ".tts-base.txt") }

// VenvBase 读取"这个 venv 是用谁建的"。
func (e *Env) VenvBase() *string {
	raw, err := os.ReadFile(e.venvBaseFile())
	if err != nil {
		return nil
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return nil
	}
	return &text
}

func (e *Env) recordVenvBase() {
	_ = os.WriteFile(e.venvBaseFile(), []byte(e.baseLabel()), 0o644)
}

// BaseMismatch 表示 venv 已存在但基础解释器与当前选择不一致。
func (e *Env) BaseMismatch() bool {
	if !FileExists(e.VenvPython()) {
		return false
	}
	recorded := "auto"
	if base := e.VenvBase(); base != nil {
		recorded = *base
	}
	return recorded != e.baseLabel()
}

// RecreateVenv 删除 venv（下次 Install 会用当前基础解释器重建）。
func (e *Env) RecreateVenv(bus *events.EventBus) error {
	if _, err := os.Stat(e.venvDir); err == nil {
		bus.Info("env", "删除旧虚拟环境 "+e.venvDir)
		if err := os.RemoveAll(e.venvDir); err != nil {
			return fmt.Errorf("删除 %s 失败: %w", e.venvDir, err)
		}
	}
	return nil
}

// PythonDir 是内置 worker 源码目录。
func (e *Env) PythonDir() string { return e.pythonDir }

// VenvDir 是虚拟环境目录。
func (e *Env) VenvDir() string { return e.venvDir }

// VenvPython 返回 venv 里的解释器路径。
func (e *Env) VenvPython() string {
	if runtime.GOOS == "windows" {
		exe := filepath.Join(e.venvDir, "Scripts", "python.exe")
		if FileExists(exe) {
			return exe
		}
		fallback := filepath.Join(e.venvDir, "bin", "python")
		if FileExists(fallback) {
			return fallback
		}
		return exe
	}
	return filepath.Join(e.venvDir, "bin", "python")
}

// VenvReady 表示 venv 存在且关键包可导入。
func (e *Env) VenvReady() bool {
	if !FileExists(e.VenvPython()) {
		return false
	}
	_, err := e.probeModules()
	return err == nil
}

func (e *Env) probeModules() ([]string, error) {
	py := e.VenvPython()
	if !FileExists(py) {
		return nil, fmt.Errorf("venv python 不存在")
	}
	names := make([]string, 0, len(moduleProbes))
	seen := map[string]bool{}
	for _, probe := range moduleProbes {
		if seen[probe.module] {
			continue // 同一模块可能映射到多个 extra 组，探测时只报一次
		}
		seen[probe.module] = true
		names = append(names, fmt.Sprintf("%q", probe.module))
	}
	script := `import importlib.util as u, json
mods = [` + strings.Join(names, ",") + `]
out = [m for m in mods if u.find_spec(m) is not None]
# torchaudio 2.9 起音频解码要靠 torchcodec，没装的话 coqui 连 import 都会炸。
# 这种情况把 TTS 当成没装，UI 上就能重新点「下载」把 coqui extra（含 torchcodec）补回来。
if "TTS" in out and u.find_spec("torchcodec") is None:
    try:
        from importlib.metadata import version
        major, minor = (int(x) for x in version("torch").split("+")[0].split(".")[:2])
        if (major, minor) >= (2, 9):
            out.remove("TTS")
    except Exception:
        pass
print(json.dumps(out))
`

	out, err := runOutput(20*time.Second, py, "-c", script)
	if err != nil {
		return nil, err
	}
	var mods []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &mods); err != nil {
		return []string{}, nil
	}
	return mods, nil
}

// Status 汇总 venv 状态。
func (e *Env) Status(toolHint string) EnvStatus {
	venvPython := e.VenvPython()
	venvExists := FileExists(venvPython)

	modules := []string{}
	if venvExists {
		if found, err := e.probeModules(); err == nil {
			modules = found
		}
	}

	baseInstalled := false
	if venvExists {
		_, err := runOutputEnv(20*time.Second, []string{"PYTHONPATH=" + e.pythonDir}, venvPython,
			"-c", "import tts_worker, sys; print(tts_worker.__file__)")
		baseInstalled = err == nil
	}
	ready := venvExists && baseInstalled

	extras := []string{}
	for _, probe := range moduleProbes {
		for _, have := range modules {
			if have != probe.module {
				continue
			}
			if !contains(extras, probe.extra) {
				extras = append(extras, probe.extra)
			}
		}
	}

	tool := toolHint
	if tool == "" {
		tool = "venv"
	}

	status := EnvStatus{
		Ready:        ready,
		Tool:         tool,
		Extras:       extras,
		Modules:      modules,
		VenvBase:     e.VenvBase(),
		SystemPython: e.DetectSystemPython(),
		BaseMismatch: e.BaseMismatch(),
	}
	if venvExists {
		status.VenvPython = &venvPython
	}
	status.BasePython = e.Base()
	if status.BasePython == nil {
		status.BasePython = status.SystemPython
	}
	switch {
	case ready:
		status.Message = "python 环境已就绪"
	case venvExists:
		status.Message = "venv 已创建，但 tts_worker 尚未安装"
	default:
		status.Message = "尚未创建 python 环境"
	}
	return status
}

// TerseStatus 是**不探测依赖**的粗状态：只看 venv python 在不在。
//
// 专用环境没激活时没必要去起 python 探一遍（每次几百毫秒），「Python 环境」页
// 画列表用这个就够了；真的切过去再跑 Status 细查。
func (e *Env) TerseStatus(toolHint string) EnvStatus {
	venvPython := e.VenvPython()
	tool := toolHint
	if tool == "" {
		tool = "venv"
	}
	status := EnvStatus{
		Tool:     tool,
		Extras:   []string{},
		Modules:  []string{},
		VenvBase: e.VenvBase(),
	}
	status.BasePython = e.Base()
	if FileExists(venvPython) {
		status.VenvPython = &venvPython
		status.Message = "venv 已创建，切到这组时才会检测依赖"
	} else {
		status.Message = "尚未创建 python 环境"
	}
	return status
}

// DetectSystemPython 找一个可用的系统 python（供测试/兜底使用）。
func (e *Env) DetectSystemPython() *string {
	for _, candidate := range []string{"python3", "python", "py"} {
		_, err := runOutput(10*time.Second, candidate, "-c", "import sys;print(sys.version.split()[0])")
		if err == nil {
			name := candidate
			return &name
		}
	}
	return nil
}

// DetectUv 返回 `uv --version` 的输出（没装返回 nil）。
func DetectUv() *string {
	out, err := runOutput(10*time.Second, "uv", "--version")
	if err != nil {
		return nil
	}
	text := strings.TrimSpace(out)
	return &text
}

// EnsureVenv 创建 venv（幂等）。
func (e *Env) EnsureVenv(bus *events.EventBus) error {
	if FileExists(e.VenvPython()) {
		return nil
	}
	bus.Env("installing", "正在创建 python 虚拟环境…")

	if uv := DetectUv(); uv != nil {
		bus.Info("env", "使用 uv 创建 venv ("+*uv+")")
		args := []string{"venv", "--seed"}
		if base := e.Base(); base != nil {
			args = append(args, "--python", *base)
		}
		args = append(args, e.venvDir)
		ok, err := RunStreaming(exec.Command("uv", args...), bus, "env")
		if err != nil {
			bus.Warn("env", "uv 创建 venv 出错: "+err.Error()+"，回退到 venv 模块")
		} else if !ok {
			bus.Warn("env", "uv 创建 venv 失败，回退到 venv 模块")
		}
	}

	if !FileExists(e.VenvPython()) {
		system := ""
		if base := e.Base(); base != nil {
			system = *base
		} else if detected := e.DetectSystemPython(); detected != nil {
			system = *detected
		}
		if system == "" {
			return fmt.Errorf("找不到可用的系统 python（需要 python >= 3.9）")
		}
		bus.Info("env", "使用 "+system+" -m venv 创建虚拟环境")
		ok, err := RunStreaming(exec.Command(system, "-m", "venv", e.venvDir), bus, "env")
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("创建虚拟环境失败")
		}
	}

	if !FileExists(e.VenvPython()) {
		return fmt.Errorf("虚拟环境创建失败，未找到 %s", e.VenvPython())
	}
	e.recordVenvBase()
	bus.Env("installing", "虚拟环境就绪")
	return nil
}

// Install 安装（或补装）worker 及其 extras。幂等：重复调用只会安装缺的部分。
//
// sources 是额外的「官方仓库源码目录」（`pip install -e <dir>`）：IndexTTS 2 这类
// 模型不能靠我们的 pyproject 声明依赖，得把官方仓库的代码和它钉死的依赖一起装进
// 自己的专用环境。
func (e *Env) Install(bus *events.EventBus, extras []string, sources ...string) error {
	if err := e.EnsureVenv(bus); err != nil {
		return err
	}

	spec := "."
	if len(extras) > 0 {
		spec = fmt.Sprintf(".[%s]", strings.Join(extras, ","))
	}

	if err := e.installSpec(bus, spec, e.pythonDir); err != nil {
		return err
	}
	for _, dir := range sources {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		if err := e.installSpec(bus, dir, e.dirOf(dir)); err != nil {
			return err
		}
	}
	bus.Env("ready", "python 环境就绪")
	return nil
}

// installSpec 跑一次 `pip install -e <spec>`（spec 是 `.` / `.[extras]` / 绝对路径）。
func (e *Env) installSpec(bus *events.EventBus, spec, dir string) error {
	var cmd *exec.Cmd
	if DetectUv() != nil {
		cmd = exec.Command("uv", "pip", "install", "--python", e.VenvPython(), "-e", spec)
	} else {
		cmd = exec.Command(e.VenvPython(), "-m", "pip", "install", "--upgrade", "-e", spec)
	}
	cmd.Dir = dir

	bus.Env("installing", fmt.Sprintf("安装 python 依赖（-e %s）…", spec))
	bus.Info("env", fmt.Sprintf("在 %s 中执行 pip install -e %s", dir, spec))

	ok, err := RunStreaming(cmd, bus, "pip")
	if err != nil {
		bus.Env("error", "python 依赖安装失败")
		return err
	}
	if !ok {
		bus.Env("error", "python 依赖安装失败")
		return fmt.Errorf("python 依赖安装失败，详见日志")
	}
	return nil
}

// dirOf 返回一个路径的目录（本身是目录就原样返回）。
func (e *Env) dirOf(path string) string {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return path
	}
	return filepath.Dir(path)
}

// Command 直接使用 venv python 构造一条命令。
func (e *Env) Command(args ...string) *exec.Cmd {
	return exec.Command(e.VenvPython(), args...)
}

// WorkerCommand 构造 worker 子进程命令（JSONL 协议，stdio 交互）。
//
// hfEndpoint 是后端探测时实际通的那个端点（官方站不通会自动退到镜像）；
// 不传就只看进程环境里的 `HF_ENDPOINT`。
func (e *Env) WorkerCommand(spec models.ModelSpec, p *paths.Paths, hfEndpoint string) *exec.Cmd {
	voicesRaw, err := json.Marshal(spec.Voices)
	if err != nil {
		voicesRaw = []byte("[]")
	}
	optionsRaw, err := json.Marshal(spec.OptionsJSON())
	if err != nil {
		optionsRaw = []byte("{}")
	}

	args := []string{
		"-m", "tts_worker", "serve",
		"--model-id", spec.ID,
		"--model-name", spec.Name,
		"--engine", spec.Engine,
		"--repo", spec.Repo,
		"--sample-rate", fmt.Sprint(spec.SampleRate),
		"--voices", string(voicesRaw),
		"--options", string(optionsRaw),
		"--cache-dir", p.HFHome(),
		"--out-dir", p.OutDir(),
	}
	cmd := exec.Command(e.VenvPython(), args...)
	cmd.Dir = e.pythonDir
	cmd.Env = append(os.Environ(),
		"PYTHONUNBUFFERED=1",
		"PYTHONIOENCODING=utf-8",
		"PYTHONPATH="+e.pythonDir,
		"TTS_HOME="+p.Root,
		"HF_HOME="+p.ModelsDir(),
		"HF_HUB_CACHE="+p.HFHome(),
		"HF_HUB_DISABLE_TELEMETRY=1",
	)
	// 用户在环境里显式指定的优先，其次是后端探测出来的那个
	// （两者一致时也是显式的更好：worker 少一次自己的判断）。
	endpoint := strings.TrimSpace(os.Getenv("HF_ENDPOINT"))
	if endpoint == "" {
		endpoint = strings.TrimSpace(hfEndpoint)
	}
	if endpoint != "" {
		cmd.Env = append(cmd.Env, "HF_ENDPOINT="+endpoint)
	}
	return cmd
}

// ConvertCommand 构造「把任意音频转成 16bit 单声道 wav」的命令。
//
// 用 venv 里的 python 跑 `tts_worker.convert`：解码器（soundfile / wave /
// ffmpeg）都在那边排队，Go 这边不用为了 mp3 / m4a 拉一堆解码依赖。
func (e *Env) ConvertCommand(in, out string) *exec.Cmd {
	cmd := exec.Command(e.VenvPython(),
		"-m", "tts_worker.convert",
		"--in", in,
		"--out", out,
	)
	cmd.Dir = e.pythonDir
	cmd.Env = append(os.Environ(),
		"PYTHONUNBUFFERED=1",
		"PYTHONIOENCODING=utf-8",
		"PYTHONPATH="+e.pythonDir,
	)
	return cmd
}

// RunStreaming 运行命令并把输出逐行推到事件总线。返回是否成功（exit code 0）。
func RunStreaming(cmd *exec.Cmd, bus *events.EventBus, source string) (bool, error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false, fmt.Errorf("无法获取 stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return false, fmt.Errorf("无法获取 stderr: %w", err)
	}
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		return false, fmt.Errorf("无法启动命令: %w", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		scanLines(stdout, func(line string) { bus.Info(source, line) })
	}()
	go func() {
		defer wg.Done()
		scanLines(stderr, func(line string) { bus.Warn(source, line) })
	}()

	waitErr := cmd.Wait()
	wg.Wait()
	if waitErr != nil {
		var exit *exec.ExitError
		if ok := asExitError(waitErr, &exit); ok {
			return false, nil
		}
		return false, waitErr
	}
	return true, nil
}

func scanLines(reader io.Reader, each func(string)) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		each(scanner.Text())
	}
}

func asExitError(err error, target **exec.ExitError) bool {
	if exit, ok := err.(*exec.ExitError); ok {
		*target = exit
		return true
	}
	return false
}

func runOutput(timeout time.Duration, name string, args ...string) (string, error) {
	return runOutputEnv(timeout, nil, name, args...)
}

func runOutputEnv(timeout time.Duration, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// FileExists 判断路径是存在的文件。
func FileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}
