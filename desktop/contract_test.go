package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oneo-me/nsgo/nsgotest"
)

// 这两条用例默认跳过，只有把 TTS_API_PROBE 指到一个真实在跑的 tts-server 时才执行：
//
//	TTS_API_PROBE=http://127.0.0.1:8848 go test -run TestReal ./...
//
// 它们验证 Go 侧的解析与渲染跟真实后端的 JSON 对得上。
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
	if len(models.Models) < 3 {
		t.Fatalf("模型数 = %d，至少要有 breeze-tts-2 / edge-tts / kokoro-82m", len(models.Models))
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
	for _, want := range []string{"breeze-tts-2", "edge-tts", "kokoro-82m", "xtts-v2", "your-tts"} {
		if !ids[want] {
			t.Errorf("少了模型 %s", want)
		}
	}

	// 每个模型都要有 weights 状态；没有 repo 的（edge-tts / your-tts）直接算就绪
	byID := map[string]ModelInfo{}
	for _, m := range models.Models {
		byID[m.ID] = m
		if m.Weights.State == "" {
			t.Errorf("%s 缺少 weights.state", m.ID)
		}
		if m.WeightsCached != m.Weights.Ready() {
			t.Errorf("%s 的 weights_cached 与 weights.state 不一致", m.ID)
		}
	}
	if !byID["your-tts"].Weights.Ready() {
		t.Error("your-tts 没有 HF 仓库，应该直接 ready")
	}
	// 离线环境下 breeze 没下权重：不许激活，且要给出 409
	if !byID["breeze-tts-2"].Weights.Ready() {
		err := cl.do(ctx, "POST", "/api/models/breeze-tts-2/activate", nil, nil, 20*time.Second)
		if err == nil {
			t.Fatal("权重没下完却激活成功了")
		}
		if !strings.Contains(err.Error(), "还不能激活") {
			t.Fatalf("激活错误信息不对: %v", err)
		}
	}

	var settings SettingsResponse
	if err := cl.do(ctx, "GET", "/api/settings", nil, &settings, 20*time.Second); err != nil {
		t.Fatalf("/api/settings: %v", err)
	}
	if settings.ModelsDir == "" || settings.OutDir == "" || settings.Root == "" {
		t.Errorf("/api/settings 目录没解析出来: %+v", settings)
	}

	var history struct {
		Items []HistoryEntry `json:"items"`
	}
	if err := cl.do(ctx, "GET", "/api/history?limit=10", nil, &history, 20*time.Second); err != nil {
		t.Fatalf("/api/history: %v", err)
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
	app.WaitFor("text:Kokoro-82M", 10*time.Second)
	app.Find("text:BreezeTTS 2")
	app.Find("text:breeze")

	// 真实后端上 breeze 的权重通常没下载：卡片写「未下载」，只有「下载」按钮
	app.Find("text:未下载")
	app.Find("id:download-breeze-tts-2")
	if app.Query("id:enable-breeze-tts-2") != nil {
		t.Error("权重没下完的模型不该有「启用」按钮")
	}
	// your-tts 没有 HF 仓库（权重走 GitHub release），不该出现「下载」按钮
	if app.Query("id:download-your-tts") != nil {
		t.Error("没有仓库的模型不该出现「下载」按钮")
	}
	app.Find("id:enable-your-tts")

	app.Press("text:解释器与 venv")
	app.WaitFor("text:应用内托管", 5*time.Second)

	app.Press("text:进度与错误")
	app.WaitFor("text:最新的在最上面", 5*time.Second)
}
