package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/oneo-me/nsgo/nsgotest"
)

// fixture 是一个够用的假后端：只回固定 JSON，并记下收到的请求。
type fixture struct {
	mu       sync.Mutex
	requests []string
	server   *httptest.Server
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "service": "tts-server", "version": "0.1.0"})
	})
	mux.HandleFunc("/api/models", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"models": []any{
				map[string]any{
					"id": "mock", "name": "Mock 引擎", "engine": "mock",
					"description": "用正弦波假装人声，离线可用。",
					"languages":   []string{"zh"}, "sample_rate": 22050,
					"voices": []any{
						map[string]any{"id": "sine", "name": "正弦"},
						map[string]any{"id": "formant", "name": "共振峰"},
					},
					"runtime": map[string]any{"state": "idle", "updated_at": 0, "voices": []string{}},
					"active":  false, "installed": false, "weights_cached": false,
				},
				map[string]any{
					"id": "edge-tts", "name": "Edge TTS", "engine": "edge",
					"description": "微软在线语音，需要网络。",
					"languages":   []string{"zh", "en"}, "sample_rate": 24000,
					"voices":  []any{map[string]any{"id": "zh-CN-XiaoxiaoNeural"}},
					"runtime": map[string]any{"state": "running", "updated_at": 0, "voices": []string{"zh-CN-XiaoxiaoNeural"}},
					"active":  true, "installed": true, "weights_cached": false,
					"extras": []string{"edge"},
				},
			},
			"env":    map[string]any{"ready": true, "tool": "uv", "python_version": "3.12.3", "modules": []string{"soundfile"}},
			"active": "edge-tts",
		})
	})
	mux.HandleFunc("/api/logs", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"events": []any{
			map[string]any{"type": "log", "ts": time.Now().UnixMilli(), "level": "info", "source": "core", "message": "准备完成"},
		}})
	})
	mux.HandleFunc("/api/python", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"report": map[string]any{
				"interpreters": []any{
					map[string]any{"id": "3.12.3", "path": "/usr/bin/python3", "version": "3.12.3", "source": "system", "label": "系统", "usable": true, "selected": true},
				},
				"managed":       map[string]string{"3.11.9": "/home/u/.tts/pythons/3.11.9/bin/python3"},
				"managed_bytes": 52428800,
				"platform":      "x86_64-unknown-linux-gnu",
				"can_download":  true,
				"recommended":   []string{"3.12", "3.11"},
			},
			"env": map[string]any{"ready": true, "tool": "uv", "base_mismatch": false},
		})
	})
	mux.HandleFunc("/api/models/mock/activate", func(w http.ResponseWriter, r *http.Request) {
		f.record("POST /api/models/mock/activate")
		writeJSON(w, map[string]any{"ok": true, "model": "mock", "runtime": map[string]any{"state": "running"}})
	})
	mux.HandleFunc("/api/synthesize", func(w http.ResponseWriter, r *http.Request) {
		f.record("POST /api/synthesize")
		writeJSON(w, map[string]any{
			"model": "mock", "voice": "sine", "audio_path": "/tmp/out/mock.wav",
			"audio_url": "/audio/mock.wav", "sample_rate": 22050, "duration_ms": 1390,
		})
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fixture) record(line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, line)
}

func (f *fixture) seen(line string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if r == line {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// TestAgainstFakeBackend 用假后端跑一遍真实交互：列表 → 激活 → 合成 → 试听。
func TestAgainstFakeBackend(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:Mock 引擎", 5*time.Second)
	app.Find("text:Edge TTS")
	app.Find("text:当前激活")
	app.Find("text:准备权重、激活 worker，随时换一个模型说话")

	app.Press("id:activate-mock")
	if !f.seen("POST /api/models/mock/activate") {
		t.Fatal("点「激活」没有发出请求")
	}

	app.Press("text:试听与参数")
	app.Press("id:synth-sample")
	app.Press("id:synth-run")
	if !f.seen("POST /api/synthesize") {
		t.Fatal("点「合成」没有发出请求")
	}
	app.WaitFor("text:最近一次合成", 5*time.Second)
	app.Find("text:1.39 秒")
	app.Find("text:mock.wav")

	app.Press("text:解释器与 venv")
	app.WaitFor(`text:/^3\.11\.9$/`, 5*time.Second)
	app.Find("text:50 MiB")
}

// TestSpawnDisabled 没有后端时不自动拉起进程，只提示。
func TestSpawnDisabled(t *testing.T) {
	t.Setenv("TTS_API", "http://127.0.0.1:1")
	t.Setenv("TTS_NO_SPAWN", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:后端未运行", 5*time.Second)
}

// TestSpawnRealBackend 验证「连不上就自己拉起 tts-server」这条路：
//
//	TTS_SPAWN_PROBE=1 TTS_PORT=8853 go test -run TestSpawnRealBackend ./...
//
// 需要先把后端编出来（`just build` 或 `cargo build -p tts-server`）。
func TestSpawnRealBackend(t *testing.T) {
	if os.Getenv("TTS_SPAWN_PROBE") == "" {
		t.Skip("设置 TTS_SPAWN_PROBE=1 才会真的拉起 tts-server")
	}
	if bin, ok := findServer(); !ok {
		t.Fatalf("没找到 tts-server（先 cargo build -p tts-server）")
	} else {
		t.Logf("使用后端 %s", bin)
	}
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:Mock 合成器", 3*time.Minute)
	app.Find("text:后端已就绪")
}
