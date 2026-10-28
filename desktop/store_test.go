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
	// breezeReady 让假后端把 breeze 的权重报成已就绪（默认 false，即下载中）。
	breezeReady bool
	// breezeInstalling 让 breeze 停在「装依赖」这一步：还没开始下权重，
	// 也就没有百分比，桌面壳得给不确定态进度条。
	breezeInstalling bool
}

func (f *fixture) setBreezeInstalling(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.breezeInstalling = on
}

func (f *fixture) breezeIsInstalling() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.breezeInstalling
}

func (f *fixture) breezeIsReady() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.breezeReady
}

func (f *fixture) setBreezeReady(ready bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.breezeReady = ready
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "service": "tts-server", "version": "0.1.0"})
	})
	mux.HandleFunc("/api/models", func(w http.ResponseWriter, r *http.Request) {
		breezeWeights := map[string]any{
			"state": "downloading", "downloaded_bytes": 1073741824,
			"total_bytes": 2147483648, "files_done": 3, "files_total": 6,
			"percent": 50.0, "message": "正在下载 model.safetensors",
		}
		if f.breezeIsReady() {
			breezeWeights = map[string]any{"state": "ready", "downloaded_bytes": 2147483648, "total_bytes": 2147483648, "percent": 100.0}
		}
		if f.breezeIsInstalling() {
			breezeWeights = map[string]any{"state": "missing", "downloaded_bytes": 0, "total_bytes": 0}
		}
		breezeRuntime := map[string]any{"state": "preparing", "updated_at": 0, "voices": []string{}}
		if f.breezeIsInstalling() {
			breezeRuntime = map[string]any{
				"state":      "preparing",
				"updated_at": time.Now().Add(-90 * time.Second).UnixMilli(),
				"voices":     []string{},
				"message":    "开始准备",
			}
		}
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
					"active":  false, "installed": false, "weights_cached": true,
					"weights": map[string]any{"state": "ready", "downloaded_bytes": 0, "total_bytes": 0},
				},
				map[string]any{
					"id": "edge-tts", "name": "Edge TTS", "engine": "edge",
					"description": "微软在线语音，需要网络。",
					"languages":   []string{"zh", "en"}, "sample_rate": 24000,
					"voices":  []any{map[string]any{"id": "zh-CN-XiaoxiaoNeural"}},
					"runtime": map[string]any{"state": "running", "updated_at": 0, "voices": []string{"zh-CN-XiaoxiaoNeural"}},
					"active":  true, "installed": true, "weights_cached": true,
					"weights": map[string]any{"state": "ready", "downloaded_bytes": 0, "total_bytes": 0},
					"extras":  []string{"edge"},
				},
				map[string]any{
					"id": "breeze-tts-2", "name": "BreezeTTS 2", "engine": "hf-transformers",
					"description": "Breeze 语音模型，需要先下权重。",
					"languages":   []string{"zh"}, "sample_rate": 24000,
					"voices":  []any{map[string]any{"id": "default", "name": "默认"}},
					"repo":    "BreezeBlue/Breeze-TTS-2",
					"runtime": breezeRuntime,
					"active":  false, "installed": true,
					"extras":         []string{"torch"},
					"weights":        breezeWeights,
					"weights_cached": f.breezeIsReady(),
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
	mux.HandleFunc("/api/models/breeze-tts-2/activate", func(w http.ResponseWriter, r *http.Request) {
		// 真后端在权重没下完时回 409，桌面壳要把这句话原样显示出来
		f.record("POST /api/models/breeze-tts-2/activate")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "BreezeTTS 2 还不能激活：已下载 1.0 GiB / 2.0 GiB（50%）。先在「模型」页点「继续下载」把权重下完。",
		})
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

// TestWeightsGate 权重没下完时：显示进度条与百分比、按钮变「继续下载」、
// 激活按钮不可点（点了也不会发请求）。
func TestWeightsGate(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	app.Find("text:下载中 · 1.0 GiB / 2.0 GiB · 50% · 3/6 文件")
	app.Find("text:正在下载 model.safetensors")
	// 下载中不能重复点准备
	prep := app.Find("id:prepare-breeze-tts-2")
	app.Find("text:下载中…")
	if !prep.Props.Disabled {
		t.Fatal("下载中时「准备」按钮应该是禁用的")
	}

	// 未下完的模型不许激活
	activate := app.Find("id:activate-breeze-tts-2")
	if !activate.Props.Disabled {
		t.Fatal("权重没下完时「激活」按钮应该是禁用的")
	}
	if f.seen("POST /api/models/breeze-tts-2/activate") {
		t.Fatal("权重没下完却发出了激活请求")
	}

	// 下完的模型不受影响
	app.Press("id:activate-mock")
	if !f.seen("POST /api/models/mock/activate") {
		t.Fatal("就绪模型「激活」失效了")
	}
}

// TestActivateConflictShown 后端回 409 时把原始提示显示给用户。
func TestActivateConflictShown(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	// 权重看着就绪（按钮可点），但后端仍然判定没准备好 —— 真实的竞态：
	// 列表刚拉到就绪，缓存却被删了 / 依赖没装。此时要把后端的话原样显示。
	f.setBreezeReady(true)
	app.WaitUntil(5*time.Second, func() bool {
		v := app.Find("id:activate-breeze-tts-2")
		return v != nil && !v.Props.Disabled
	})
	app.Press("id:activate-breeze-tts-2")
	app.WaitFor("text:还不能激活", 5*time.Second)
}

// TestInstallingShowsProgress 装依赖阶段没有百分比，也得有「在动」的进度条 + 时间。
func TestInstallingShowsProgress(t *testing.T) {
	f := newFixture(t)
	f.setBreezeInstalling(true)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	// 不确定态进度条（同一根条，percent 为 nil）
	if app.Find("id:weights-bar-breeze-tts-2") == nil {
		t.Fatal("装依赖时没有进度条")
	}
	app.Find("text:/开始准备 · 已 1 分/")
	// 「点准备」的提示别和进度条一起刷屏
	if app.Query("text:权重还没下载") != nil {
		t.Fatal("装依赖时不该再显示「权重还没下载」")
	}
}

// TestSynthPickerBlocksNotReady 权重没下完的模型在「合成」页选不了，也点不了合成。
func TestSynthPickerBlocksNotReady(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	app.Press("text:试听与参数")
	app.WaitFor("id:pick-breeze-tts-2", 5*time.Second)

	pick := app.Find("id:pick-breeze-tts-2")
	if !pick.Props.Disabled {
		t.Fatal("权重没下完的模型不该能选")
	}
	app.Find("text:BreezeTTS 2（未就绪）")

	// 就绪的模型照旧能合成（默认选的是激活/就绪的那个）
	run := app.Find("id:synth-run")
	if run.Props.Disabled {
		t.Fatal("就绪模型下「合成」不该禁用")
	}
	app.Press("id:synth-sample")
	app.Press("id:synth-run")
	if !f.seen("POST /api/synthesize") {
		t.Fatal("就绪模型合成没有发出请求")
	}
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
