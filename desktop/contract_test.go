package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/oneo-me/nsgo/nsgotest"
)

// 这两条用例默认跳过，只有把 TTS_API_PROBE 指到一个真实在跑的 tts-server 时才执行：
//
//	TTS_API_PROBE=http://127.0.0.1:8848 go test -run TestReal ./...
//
// 它们验证 Go 侧的解析与渲染跟 Rust 后端的真实 JSON 对得上。
func probeBase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TTS_API_PROBE")
	if base == "" {
		t.Skip("设置 TTS_API_PROBE=http://127.0.0.1:8848 才会跑真实后端用例")
	}
	return base
}

func TestRealBackendContract(t *testing.T) {
	cl := newClient(probeBase(t))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var models struct {
		Models []ModelInfo `json:"models"`
		Env    EnvStatus   `json:"env"`
		Active *string     `json:"active"`
	}
	if err := cl.do(ctx, "GET", "/api/models", nil, &models, 20*time.Second); err != nil {
		t.Fatalf("/api/models: %v", err)
	}
	if len(models.Models) != 3 {
		t.Fatalf("模型数 = %d，期望 3", len(models.Models))
	}
	ids := map[string]bool{}
	for _, m := range models.Models {
		ids[m.ID] = true
		if m.Engine == "" || m.Name == "" {
			t.Errorf("%s 缺少 engine/name: %+v", m.ID, m)
		}
		if m.Runtime.State == "" {
			t.Errorf("%s 缺少 runtime.state", m.ID)
		}
	}
	for _, want := range []string{"breeze-tts-2", "edge-tts", "mock"} {
		if !ids[want] {
			t.Errorf("少了模型 %s", want)
		}
	}

	var logs struct {
		Events []Event `json:"events"`
	}
	if err := cl.do(ctx, "GET", "/api/logs?limit=20", nil, &logs, 20*time.Second); err != nil {
		t.Fatalf("/api/logs: %v", err)
	}

	var python struct {
		Report PythonReport `json:"report"`
		Env    EnvStatus    `json:"env"`
	}
	if err := cl.do(ctx, "GET", "/api/python", nil, &python, 20*time.Second); err != nil {
		t.Fatalf("/api/python: %v", err)
	}
	if python.Report.Platform == "" {
		t.Error("/api/python 没有 platform")
	}
	if len(python.Report.Recommended) == 0 {
		t.Error("/api/python 没有 recommended")
	}
}

func TestRealBackendUI(t *testing.T) {
	base := probeBase(t)
	t.Setenv("TTS_API", base)
	t.Setenv("TTS_NO_SPAWN", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:Mock 合成器", 10*time.Second)
	app.Find("text:BreezeTTS 2")
	app.Find("text:hf-transformers")

	app.Press("text:解释器与 venv")
	app.WaitFor("text:应用内托管", 5*time.Second)

	app.Press("text:进度与错误")
	app.WaitFor("text:最新的在最上面", 5*time.Second)
}
