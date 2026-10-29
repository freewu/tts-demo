// Package worker 管理 python worker 子进程与 JSONL 协议。
//
// 协议（每行一个 JSON）：
//
//	请求  {"id":"1","cmd":"load"}
//	     {"id":"2","cmd":"synthesize","text":"...","voice":"xx","speed":1.0}
//	     {"id":"3","cmd":"prefetch"} / {"cmd":"shutdown"} / {"cmd":"voices"}
//	回复  {"id":"1","type":"result","ok":true,"voices":[...]}
//	     {"id":"2","type":"error","message":"..."}
//	异步  {"type":"log","level":"info","message":"..."}
//	     {"type":"progress","stage":"download","percent":42.0,"message":"..."}
package worker

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluefrog/tts-manager/internal/events"
	"github.com/bluefrog/tts-manager/internal/models"
	"github.com/bluefrog/tts-manager/internal/paths"
	"github.com/bluefrog/tts-manager/internal/pyenv"
)

// State 是 worker 的运行状态。
type State struct {
	Running bool     `json:"running"`
	Ready   bool     `json:"ready"`
	PID     *int     `json:"pid"`
	Model   string   `json:"model"`
	Voices  []string `json:"voices"`
	Message *string  `json:"message"`
}

// SynthOptions 是一次合成请求。
type SynthOptions struct {
	Text   string  `json:"text"`
	Voice  *string `json:"voice,omitempty"`
	Speed  float32 `json:"speed"`
	Format *string `json:"format,omitempty"`
	// Extra 是透传字段（例如参考音频、情感标签）。
	Extra json.RawMessage `json:"extra,omitempty"`
}

// SynthResult 是一次合成的结果。
type SynthResult struct {
	AudioPath  string          `json:"audio_path"`
	SampleRate uint32          `json:"sample_rate"`
	Duration   uint64          `json:"duration_ms"`
	Meta       json.RawMessage `json:"meta,omitempty"`
}

// Worker 是一个运行中的 worker 进程。
type Worker struct {
	ModelID string
	Engine  string
	PID     *int

	stdin   io.WriteCloser
	stdinMu sync.Mutex

	proc   *exec.Cmd
	procMu sync.Mutex

	pending   map[string]chan map[string]any
	pendingMu sync.Mutex

	state   State
	stateMu sync.Mutex

	ev  *events.EventBus
	seq atomic.Uint64

	exited chan struct{}
	once   sync.Once
}

// Spawn 启动 worker 子进程。
func Spawn(spec models.ModelSpec, env *pyenv.Env, p *paths.Paths, bus *events.EventBus, hfEndpoint string) (*Worker, error) {
	if !pyenv.FileExists(env.VenvPython()) {
		return nil, fmt.Errorf("python 环境未就绪：%s 不存在", env.VenvPython())
	}
	cmd := env.WorkerCommand(spec, p, hfEndpoint)

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("无法获取 worker stdin: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("无法获取 worker stdout: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("无法获取 worker stderr: %w", err)
	}

	bus.Info(spec.ID, "启动 worker："+spec.ID)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 worker 失败（%s）: %w", env.VenvPython(), err)
	}

	pid := cmd.Process.Pid
	voices := make([]string, 0, len(spec.Voices))
	for _, voice := range spec.Voices {
		voices = append(voices, voice.ID)
	}

	w := &Worker{
		ModelID: spec.ID,
		Engine:  spec.Engine,
		PID:     &pid,
		stdin:   stdinPipe,
		proc:    cmd,
		pending: map[string]chan map[string]any{},
		state: State{
			Running: true,
			Ready:   false,
			PID:     &pid,
			Model:   spec.ID,
			Voices:  voices,
		},
		ev:     bus,
		exited: make(chan struct{}),
	}
	w.seq.Store(1)

	go w.readProtocol(stdoutPipe)
	go w.readStderr(stderrPipe)
	go func() {
		_ = cmd.Wait()
		w.markExited()
	}()

	return w, nil
}

func (w *Worker) source() string { return w.ModelID }

func (w *Worker) readProtocol(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 32*1024*1024)
	for scanner.Scan() {
		w.handleLine(scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		w.ev.Warn(w.source(), "读取 stdout 出错: "+err.Error())
	}
}

func (w *Worker) readStderr(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		w.ev.Log(w.source(), "stderr", line)
	}
}

func (w *Worker) markExited() {
	w.once.Do(func() {
		w.stateMu.Lock()
		w.state.Running = false
		w.state.Ready = false
		w.stateMu.Unlock()

		message := "worker 已退出"
		w.ev.Status(w.ModelID, "idle", &message)

		w.pendingMu.Lock()
		pending := w.pending
		w.pending = map[string]chan map[string]any{}
		w.pendingMu.Unlock()
		for _, ch := range pending {
			select {
			case ch <- map[string]any{"type": "error", "message": "worker 已退出"}:
			default:
			}
		}
		close(w.exited)
	})
}

func (w *Worker) handleLine(line string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		w.ev.Log(w.source(), "stdout", trimmed)
		return
	}

	kind, _ := value["type"].(string)
	if kind == "result" || kind == "error" {
		if id := stringifyID(value["id"]); id != "" {
			w.pendingMu.Lock()
			ch, ok := w.pending[id]
			delete(w.pending, id)
			w.pendingMu.Unlock()
			if ok {
				select {
				case ch <- value:
				default:
				}
				return
			}
		}
	}

	switch kind {
	case "log":
		level, _ := value["level"].(string)
		if level == "" {
			level = "info"
		}
		message, _ := value["message"].(string)
		w.ev.Log(w.source(), level, message)
	case "progress":
		stage, _ := value["stage"].(string)
		if stage == "" {
			stage = "progress"
		}
		percent := number(value["percent"])
		message, _ := value["message"].(string)
		w.ev.ProgressBytes(w.source(), stage, percent, message, ParseProgressBytes(value))
	case "ready":
		voices := stringList(value["voices"])
		w.stateMu.Lock()
		w.state.Ready = true
		if len(voices) > 0 {
			w.state.Voices = voices
		}
		w.stateMu.Unlock()
	default:
		w.ev.Log(w.source(), "stdout", trimmed)
	}
}

// Alive 表示进程还在。
func (w *Worker) Alive() bool {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	return w.state.Running
}

// Snapshot 返回当前状态。
func (w *Worker) Snapshot() State {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	state := w.state
	state.Voices = append([]string{}, w.state.Voices...)
	return state
}

// Request 发一条请求并等回复。
func (w *Worker) Request(payload map[string]any, timeout time.Duration) (map[string]any, error) {
	id := strconv.FormatUint(w.seq.Add(1)-1, 10)
	ch := make(chan map[string]any, 1)

	w.pendingMu.Lock()
	w.pending[id] = ch
	w.pendingMu.Unlock()

	payload = cloneMap(payload)
	payload["id"] = id
	line, err := json.Marshal(payload)
	if err != nil {
		w.dropPending(id)
		return nil, fmt.Errorf("序列化 worker 请求失败: %w", err)
	}

	w.stdinMu.Lock()
	_, writeErr := w.stdin.Write(append(line, '\n'))
	w.stdinMu.Unlock()
	if writeErr != nil {
		w.dropPending(id)
		return nil, fmt.Errorf("写入 worker 失败（进程可能已退出）: %w", writeErr)
	}

	select {
	case value := <-ch:
		if kind, _ := value["type"].(string); kind == "error" {
			message, _ := value["message"].(string)
			if message == "" {
				message = "worker 执行出错"
			}
			return nil, fmt.Errorf("%s", message)
		}
		return value, nil
	case <-w.exited:
		w.dropPending(id)
		return nil, fmt.Errorf("worker 通道已关闭")
	case <-time.After(timeout):
		w.dropPending(id)
		return nil, fmt.Errorf("worker 响应超时")
	}
}

func (w *Worker) dropPending(id string) {
	w.pendingMu.Lock()
	delete(w.pending, id)
	w.pendingMu.Unlock()
}

// Load 加载模型（首 token 可能很慢：允许 30 分钟）。
func (w *Worker) Load() (map[string]any, error) {
	value, err := w.Request(map[string]any{"cmd": "load"}, 30*time.Minute)
	if err != nil {
		return nil, err
	}
	voices := stringList(value["voices"])
	w.stateMu.Lock()
	w.state.Ready = true
	w.state.Message = nil
	if len(voices) > 0 {
		w.state.Voices = voices
	}
	w.stateMu.Unlock()
	return value, nil
}

// Prefetch 提前下载权重。
func (w *Worker) Prefetch() (map[string]any, error) {
	return w.Request(map[string]any{"cmd": "prefetch"}, 60*time.Minute)
}

// ListVoices 取音色列表。
func (w *Worker) ListVoices() (map[string]any, error) {
	return w.Request(map[string]any{"cmd": "voices"}, 30*time.Second)
}

// Synthesize 合成一段语音。
func (w *Worker) Synthesize(opts SynthOptions) (SynthResult, error) {
	payload := map[string]any{
		"cmd":   "synthesize",
		"text":  opts.Text,
		"speed": opts.Speed,
	}
	if opts.Voice != nil {
		payload["voice"] = *opts.Voice
	}
	if opts.Format != nil {
		payload["format"] = *opts.Format
	}
	if len(opts.Extra) > 0 {
		var extra any
		if err := json.Unmarshal(opts.Extra, &extra); err == nil {
			payload["extra"] = extra
		}
	}

	value, err := w.Request(payload, 30*time.Minute)
	if err != nil {
		return SynthResult{}, fmt.Errorf("模型 %s 合成失败: %w", w.ModelID, err)
	}

	result := SynthResult{Meta: json.RawMessage("{}")}
	if raw, err := json.Marshal(value); err == nil {
		var parsed SynthResult
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return SynthResult{}, fmt.Errorf("解析合成结果失败: %w", err)
		}
		if parsed.Meta == nil {
			parsed.Meta = json.RawMessage("{}")
		}
		result = parsed
	}
	if result.AudioPath == "" {
		return SynthResult{}, fmt.Errorf("解析合成结果失败：缺少 audio_path")
	}
	return result, nil
}

// Shutdown 优雅关闭（先发 shutdown，再 kill）。
func (w *Worker) Shutdown() {
	_, _ = w.Request(map[string]any{"cmd": "shutdown"}, 10*time.Second)
	w.Kill()
}

// Kill 强杀进程。
func (w *Worker) Kill() {
	w.procMu.Lock()
	defer w.procMu.Unlock()
	if w.proc.Process != nil {
		_ = w.proc.Process.Kill()
	}
	w.stateMu.Lock()
	w.state.Running = false
	w.state.Ready = false
	w.stateMu.Unlock()
}

// ParseProgressBytes 把 worker `progress` 事件里的 `bytes*` 字段解析成结构化进度。
//
// Python 侧一次上报齐全（总字节 / 文件数 / 当前文件名 / 单文件字节），这里只透传。
func ParseProgressBytes(value map[string]any) *events.ProgressBytes {
	num := func(key string) (uint64, bool) {
		raw, ok := value[key]
		if !ok || raw == nil {
			return 0, false
		}
		switch typed := raw.(type) {
		case float64:
			if typed < 0 {
				return 0, false
			}
			return uint64(typed), true
		case json.Number:
			parsed, err := typed.Int64()
			if err != nil || parsed < 0 {
				return 0, false
			}
			return uint64(parsed), true
		default:
			return 0, false
		}
	}

	done, hasDone := num("bytes")
	total, hasTotal := num("total_bytes")
	if !hasDone && !hasTotal {
		return nil
	}
	filesDone, _ := num("files_done")
	filesTotal, _ := num("files_total")
	fileDone, _ := num("file_bytes")
	fileTotal, _ := num("file_total_bytes")

	var file *string
	if name, ok := value["file"].(string); ok && name != "" {
		file = &name
	}
	return &events.ProgressBytes{
		Done:       done,
		Total:      total,
		FilesDone:  uint32(filesDone),
		FilesTotal: uint32(filesTotal),
		File:       file,
		FileDone:   fileDone,
		FileTotal:  fileTotal,
	}
}

func stringifyID(raw any) string {
	switch typed := raw.(type) {
	case string:
		return typed
	case float64:
		return strconv.FormatUint(uint64(typed), 10)
	case json.Number:
		return typed.String()
	default:
		return ""
	}
}

func stringList(raw any) []string {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func number(raw any) *float64 {
	switch typed := raw.(type) {
	case float64:
		return &typed
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return nil
		}
		return &parsed
	default:
		return nil
	}
}

func cloneMap(src map[string]any) map[string]any {
	out := make(map[string]any, len(src)+1)
	for key, value := range src {
		out[key] = value
	}
	return out
}
