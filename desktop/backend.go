package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// 后端进程：能连上就以“开发模式”用现成的 tts-server，连不上就自己拉起一个。

type serverProc struct {
	cmd *exec.Cmd
	out *tailWriter
}

var (
	procMu  sync.Mutex
	running *serverProc
)

const defaultPort = "8848"

// apiBase 返回后端地址：TTS_API 优先，否则按 TTS_PORT 拼本地地址。
func apiBase() string {
	if v := strings.TrimSpace(os.Getenv("TTS_API")); v != "" {
		return strings.TrimRight(v, "/")
	}
	port := strings.TrimSpace(os.Getenv("TTS_PORT"))
	if port == "" {
		port = defaultPort
	}
	return "http://127.0.0.1:" + port
}

func apiPort() string {
	if u := apiBase(); true {
		if i := strings.LastIndex(u, ":"); i >= 0 && i+1 < len(u) {
			return u[i+1:]
		}
	}
	return defaultPort
}

func exeName() string {
	if runtime.GOOS == "windows" {
		return "tts-server.exe"
	}
	return "tts-server"
}

// repoRoot 从可执行文件与当前目录向上找仓库根（config/models.toml 所在处）。
func repoRoot() string {
	var roots []string
	if exe, err := os.Executable(); err == nil {
		roots = append(roots, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		roots = append(roots, wd)
	}
	for _, start := range roots {
		dir := start
		for i := 0; i < 6; i++ {
			if _, err := os.Stat(filepath.Join(dir, "config", "models.toml")); err == nil {
				return dir
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return ""
}

// findServer 找出 tts-server 可执行文件。
func findServer() (string, bool) {
	if v := strings.TrimSpace(os.Getenv("TTS_SERVER")); v != "" {
		if _, err := os.Stat(v); err == nil {
			return v, true
		}
	}
	name := exeName()
	var candidates []string
	if root := repoRoot(); root != "" {
		// bin/ 是 scripts/goutil.py 的产物目录（just build / just dev 都落这里）
		candidates = append(candidates,
			filepath.Join(root, "bin", name),
			filepath.Join(root, "target", "release", name),
			filepath.Join(root, "target", "debug", name),
		)
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), name))
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, name))
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c, true
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, true
	}
	return "", false
}

// tailWriter 只保留最后一段输出，启动失败时好把原因给用户看。
type tailWriter struct {
	mu   sync.Mutex
	data []byte
	keep int
}

func newTailWriter(keep int) *tailWriter { return &tailWriter{keep: keep} }

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.data = append(w.data, p...)
	if len(w.data) > w.keep {
		w.data = w.data[len(w.data)-w.keep:]
	}
	return len(p), nil
}

func (w *tailWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(string(w.data))
}

// startServer 启动 tts-server 并等它健康检查通过。
func startServer(ctx context.Context, cl *client, onStatus func(string)) error {
	bin, ok := findServer()
	if !ok {
		return errors.New("没找到 tts-server：先 `just build`（或设置 TTS_SERVER 指向可执行文件）")
	}
	cmd := exec.Command(bin, "--port", apiPort())
	// 后端是控制台程序：不隐藏的话，桌面壳一起来先闪一个 cmd 黑框
	cmd.SysProcAttr = hiddenProcAttr()
	if root := repoRoot(); root != "" {
		cmd.Dir = root
	}
	out := newTailWriter(8 << 10)
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 %s 失败: %w", bin, err)
	}
	procMu.Lock()
	running = &serverProc{cmd: cmd, out: out}
	procMu.Unlock()

	deadline := time.Now().Add(3 * time.Minute)
	started := time.Now()
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			stopServer()
			return ctx.Err()
		}
		if cl.ping(ctx) {
			return nil
		}
		if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
			return fmt.Errorf("tts-server 退出了：%s", out.String())
		}
		if onStatus != nil {
			onStatus(fmt.Sprintf("正在启动后端… %ds", int(time.Since(started).Seconds())))
		}
		select {
		case <-ctx.Done():
			stopServer()
			return ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
	stopServer()
	tail := out.String()
	if tail == "" {
		tail = "（没有输出）"
	}
	return fmt.Errorf("后端启动超时：%s", tail)
}

// stopServer 结束由本进程拉起的后端（连同它的 python worker）。
func stopServer() {
	procMu.Lock()
	proc := running
	running = nil
	procMu.Unlock()
	if proc == nil || proc.cmd.Process == nil {
		return
	}
	if runtime.GOOS == "windows" {
		// 进程树要一起收掉，否则 python worker 会留在后台。
		kill := exec.Command("taskkill", "/F", "/T", "/PID", fmt.Sprint(proc.cmd.Process.Pid))
		kill.SysProcAttr = hiddenProcAttr()
		_ = kill.Run()
	} else {
		_ = proc.cmd.Process.Kill()
	}
	_, _ = proc.cmd.Process.Wait()
}
