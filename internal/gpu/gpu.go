// Package gpu 探测本机有没有可用的 CUDA（NVIDIA 显卡）。
//
// 用途只有一个：在「下载 10 GB 权重」「激活模型」之前就把「本机压根跑不了」这件事说清楚。
// 探测有两条路：
//  1. 问 venv 里的 torch（最准，能拿到显卡名、驱动版本），但要求依赖已经装好；
//  2. 退到 `nvidia-smi`（没装 torch 也能判断有没有 NVIDIA 显卡）。
//
// 两条都不通时返回 Known=false —— 宁可「不确定」，也不要误报成「没有显卡」。
package gpu

import (
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Info 是本机 CUDA 能力的探测结果。
type Info struct {
	// Available 表示有可用的 CUDA 设备（NVIDIA 显卡 + 能跑的驱动）。
	Available bool `json:"available"`
	// Known 表示探测成功。false 时 Available 没有意义（别据此拦人）。
	Known bool `json:"known"`
	// Name 是显卡名，例如 `NVIDIA GeForce RTX 4090`。
	Name string `json:"name,omitempty"`
	// Source 是探测来源：torch / nvidia-smi。
	Source string `json:"source,omitempty"`
	// Reason 是人话解释（探测失败、或者为什么不可用）。
	Reason string `json:"reason,omitempty"`
}

// Summary 是给界面用的一行文字，例如「NVIDIA GeForce RTX 4090（torch 探测）」。
func (i Info) Summary() string {
	switch {
	case i.Available && i.Name != "":
		return i.Name + "（" + i.Source + " 探测）"
	case i.Available:
		return "可用 CUDA 设备（" + i.Source + " 探测）"
	case !i.Known:
		if i.Reason != "" {
			return "未能探测：" + i.Reason
		}
		return "未能探测"
	default:
		if i.Reason != "" {
			return "没有可用的 CUDA：" + i.Reason
		}
		return "没有可用的 CUDA"
	}
}

// ttl 是缓存时间：装完依赖 / 插拔 eGPU 后最多这么久才刷新，避免每次 /api/models 都跑一次 torch。
const ttl = 90 * time.Second

var (
	mu       sync.Mutex
	cached   Info
	cachedAt time.Time
	cachedPY string
	primed   bool
)

// Probe 探测 CUDA（带缓存）。venvPython 为空时只试 nvidia-smi；force=true 忽略缓存。
func Probe(venvPython string, force bool) Info {
	mu.Lock()
	defer mu.Unlock()
	if !force && primed && cachedPY == venvPython && time.Since(cachedAt) < ttl {
		return cached
	}
	info := probe(venvPython)
	cached, cachedAt, cachedPY, primed = info, time.Now(), venvPython, true
	return info
}

func probe(venvPython string) Info {
	if venvPython != "" {
		if _, err := os.Stat(venvPython); err == nil {
			if out, err := run(45*time.Second, venvPython, "-c", torchScript); err == nil {
				if info, ok := parseTorch(out); ok {
					return info
				}
			}
		}
	}
	if info, ok := probeSMI(); ok {
		return info
	}
	return Info{
		Known:  false,
		Reason: "既没装 torch 也找不到 nvidia-smi；装完模型依赖后再看",
	}
}

// torchScript 只打印 JSON，异常也打印 JSON（不让 stderr 干扰解析）。
const torchScript = `import json
try:
    import torch
    ok = bool(torch.cuda.is_available())
    name = ""
    if ok:
        try:
            name = torch.cuda.get_device_name(0)
        except Exception:
            name = ""
    print(json.dumps({"torch": True, "ok": ok, "name": name, "version": str(torch.__version__)}))
except Exception as exc:
    print(json.dumps({"torch": False, "error": str(exc)}))
`

// parseTorch 解析 torch 探测输出。返回 ok=false 表示「torch 这路没结论」，要继续试 nvidia-smi。
func parseTorch(out string) (Info, bool) {
	line := lastJSONLine(out)
	if line == "" {
		return Info{}, false
	}
	var payload struct {
		Torch   bool   `json:"torch"`
		OK      bool   `json:"ok"`
		Name    string `json:"name"`
		Version string `json:"version"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal([]byte(line), &payload); err != nil {
		return Info{}, false
	}
	if !payload.Torch {
		// venv 里没有 torch：不确定有没有显卡，交给 nvidia-smi
		return Info{}, false
	}
	info := Info{Known: true, Available: payload.OK, Name: payload.Name, Source: "torch"}
	if !payload.OK {
		info.Reason = "torch " + payload.Version + " 看不到 CUDA 设备（torch.cuda.is_available() = False）"
	}
	return info, true
}

// probeSMI 走 nvidia-smi。找不到可执行文件/没有显卡时 ok=false。
func probeSMI() (Info, bool) {
	if runtime.GOOS == "windows" {
		// Windows 上 nvidia-smi 常在固定位置，PATH 里不一定有
		if _, err := os.Stat(`C:\Windows\System32\nvidia-smi.exe`); err != nil {
			if _, lookErr := exec.LookPath("nvidia-smi"); lookErr != nil {
				return Info{}, false
			}
		}
	}
	out, err := run(20*time.Second, "nvidia-smi", "--query-gpu=name", "--format=csv,noheader")
	if err != nil {
		return Info{}, false
	}
	names := parseSMI(out)
	if len(names) == 0 {
		return Info{}, false
	}
	return Info{Known: true, Available: true, Name: names[0], Source: "nvidia-smi"}, true
}

// parseSMI 从 `nvidia-smi --query-gpu=name --format=csv,noheader` 里取显卡名。
func parseSMI(out string) []string {
	names := make([]string, 0, 2)
	for _, line := range strings.Split(out, "\n") {
		name := strings.TrimSpace(line)
		if name == "" || strings.EqualFold(name, "[N/A]") {
			continue
		}
		names = append(names, name)
	}
	return names
}

func lastJSONLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
			return line
		}
	}
	return ""
}

// run 是唯一的子进程出口，测试里可以替换。
var run = func(timeout time.Duration, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	hideWindow(cmd)
	done := make(chan struct{})
	var out []byte
	var err error
	go func() {
		out, err = cmd.Output()
		close(done)
	}()
	select {
	case <-done:
		return string(out), err
	case <-time.After(timeout):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return "", errTimeout
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string { return "探测超时" }

var errTimeout error = timeoutErr{}
