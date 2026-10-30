package gpu

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// withRun 换掉子进程出口，测试里不出真进程。
func withRun(t *testing.T, fake func(timeout time.Duration, name string, args ...string) (string, error)) {
	t.Helper()
	old := run
	run = fake
	t.Cleanup(func() { run = old })
	resetCache(t)
}

func resetCache(t *testing.T) {
	t.Helper()
	mu.Lock()
	primed, cached, cachedPY, cachedAt = false, Info{}, "", time.Time{}
	mu.Unlock()
}

func TestParseTorch(t *testing.T) {
	cases := []struct {
		name     string
		out      string
		ok       bool
		wantInfo Info
	}{
		{
			name: "有显卡",
			out:  `{"torch": true, "ok": true, "name": "NVIDIA GeForce RTX 4090", "version": "2.9.1"}`,
			ok:   true,
			wantInfo: Info{
				Known: true, Available: true, Name: "NVIDIA GeForce RTX 4090", Source: "torch",
			},
		},
		{
			name: "有 torch 没显卡",
			out:  `{"torch": true, "ok": false, "name": "", "version": "2.15.0+cpu"}`,
			ok:   true,
			wantInfo: Info{
				Known: true, Available: false, Source: "torch",
				Reason: "torch 2.15.0+cpu 看不到 CUDA 设备（torch.cuda.is_available() = False）",
			},
		},
		{
			name: "venv 里没 torch：这路没结论",
			out:  `{"torch": false, "error": "No module named 'torch'"}`,
			ok:   false,
		},
		{
			name: "不是 JSON",
			out:  "Traceback (most recent call last):\n  ...",
			ok:   false,
		},
	}
	for _, c := range cases {
		got, ok := parseTorch(c.out)
		if ok != c.ok {
			t.Errorf("%s: ok = %v，想要 %v", c.name, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if got.Known != c.wantInfo.Known || got.Available != c.wantInfo.Available ||
			got.Name != c.wantInfo.Name || got.Source != c.wantInfo.Source {
			t.Errorf("%s: got %+v，想要 %+v", c.name, got, c.wantInfo)
		}
		if c.wantInfo.Reason != "" && got.Reason != c.wantInfo.Reason {
			t.Errorf("%s: reason = %q，想要 %q", c.name, got.Reason, c.wantInfo.Reason)
		}
	}
}

func TestParseSMI(t *testing.T) {
	out := "NVIDIA GeForce RTX 4090\n\n[N/A]\nnvidia-smi 提示：not supported\n"
	names := parseSMI(out)
	if len(names) != 2 || names[0] != "NVIDIA GeForce RTX 4090" {
		t.Fatalf("parseSMI = %v", names)
	}
	if len(parseSMI("")) != 0 {
		t.Fatal("空输出应该没有显卡")
	}
}

func TestProbeFallsBackToSMI(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Windows 上 probeSMI 会先 stat 固定路径，这里换个假的可执行文件名绕开判断
		t.Skip("Windows 上 nvidia-smi 路径判断走真实文件系统，跳过")
	}
	withRun(t, func(_ time.Duration, name string, _ ...string) (string, error) {
		if name == "nvidia-smi" {
			return "NVIDIA GeForce RTX 4070\n", nil
		}
		return "", errors.New("不该走到这里")
	})

	venv := filepath.Join(t.TempDir(), "python.exe")
	if err := os.WriteFile(venv, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// venv python 存在但 torch 探测失败 → 退到 nvidia-smi
	info := Probe(venv, true)
	if !info.Known || !info.Available || info.Source != "nvidia-smi" {
		t.Fatalf("Probe = %+v", info)
	}
	if !strings.Contains(info.Summary(), "RTX 4070") {
		t.Fatalf("Summary = %q", info.Summary())
	}
}

func TestProbeUnknownWhenNothingWorks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上 nvidia-smi 路径判断走真实文件系统，跳过")
	}
	withRun(t, func(time.Duration, string, ...string) (string, error) {
		return "", errors.New("boom")
	})
	info := Probe("", true)
	if info.Known {
		t.Fatalf("两条路都不通时应该是不确定：%+v", info)
	}
	if info.Reason == "" {
		t.Fatal("不确定时要给个原因")
	}
	if !strings.Contains(info.Summary(), "未能探测") {
		t.Fatalf("Summary = %q", info.Summary())
	}
}

func TestProbeCachesResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上 nvidia-smi 路径判断走真实文件系统，跳过")
	}
	calls := 0
	withRun(t, func(time.Duration, string, ...string) (string, error) {
		calls++
		return "NVIDIA GeForce RTX 3060\n", nil
	})
	first := Probe("", true)
	second := Probe("", false) // 走缓存
	if calls != 1 {
		t.Fatalf("第二次不该再起子进程（calls = %d）", calls)
	}
	if first != second {
		t.Fatalf("缓存不一致：%+v != %+v", first, second)
	}
	// force 会绕过缓存
	Probe("", true)
	if calls != 2 {
		t.Fatalf("force 应该重探（calls = %d）", calls)
	}
}
