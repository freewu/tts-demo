package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	// synthBlock 非空时合成任务会一直停在 running，用来观察「合成中」这一帧。
	// 关掉它就变成 done（异步任务的「跑完了」）。
	synthBlock chan struct{}
	// synthJobs 记下发出去的任务 id → 建任务时收到的文本，GET 时按 id 查。
	synthJobs map[string]string
	// cloneActive 让 your-tts 报成已启用（克隆音色相关测试用）。
	cloneActive bool
	// voices 是参考音频库，导入 / 删除都改它。
	voices []map[string]any
	// breezeInstalling 让 breeze 停在「装依赖」这一步：还没开始下权重，
	// 也就没有百分比，桌面壳得给不确定态进度条。
	breezeInstalling bool
	// extraModels 是追加在固定四条之后的模型，用来演某些尺寸/文案的极端情况
	// （比如 external 模型那一大段 blocked_reason）。测试按需临时塞。
	extraModels []map[string]any
	// groups 是 /api/python 返回的环境组；activeGroup 记当前激活的那个。
	groups      []map[string]any
	activeGroup string
	// edgeVoices 覆盖 edge-tts 的音色列表，默认只有晓晓：
	// 用来演「worker 后来报上来一批新音色」。
	edgeVoices []string
}

func (f *fixture) setExtraModels(m []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.extraModels = m
}

func (f *fixture) extraModelsSnapshot() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any{}, f.extraModels...)
}

func (f *fixture) setEdgeVoices(ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edgeVoices = ids
}

func (f *fixture) edgeVoicesNow() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.edgeVoices) == 0 {
		return []string{"zh-CN-XiaoxiaoNeural"}
	}
	return append([]string{}, f.edgeVoices...)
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

// voiceList 返回参考音频库的副本（默认只有一条）。调用方要持有 f.mu。
func (f *fixture) voiceListLocked() []map[string]any {
	if f.voices == nil {
		return []map[string]any{{
			"id": "clone-demo.wav", "name": "克隆音色 demo",
			"path": "C:/data/voices/clone-demo.wav", "size": 64000,
			"duration_ms": 4200,
		}}
	}
	return append([]map[string]any{}, f.voices...)
}

func (f *fixture) voiceList() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.voiceListLocked()
}

func (f *fixture) addVoice(v map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.voices = append([]map[string]any{v}, f.voiceListLocked()...)
}

func (f *fixture) dropVoice(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.voiceListLocked()
	kept := make([]map[string]any, 0, len(list))
	for _, v := range list {
		if v["id"] != id {
			kept = append(kept, v)
		}
	}
	f.voices = kept
}

// expandCard 展开某张模型卡的详情（默认是收起的，点标题或「详情」按钮展开）。
func expandCard(t *testing.T, app *nsgotest.App, id string) {
	t.Helper()
	app.Press("id:expand-" + id)
	app.WaitUntil(5*time.Second, func() bool { return app.Query("id:collapse-"+id) != nil })
}

func (f *fixture) setCloneActive(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cloneActive = on
}

func (f *fixture) cloneIsActive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cloneActive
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

// edgeVoiceSpecs 把音色 id 包成清单里的样子。
func edgeVoiceSpecs() []any {
	return []any{
		map[string]any{"id": "zh-CN-XiaoxiaoNeural"},
		map[string]any{"id": "zh-CN-YunxiNeural"},
	}
}

// fixtureLogTs 是假后端那条日志的时间戳：固定下来，UI 测试才能按 key 选中那一行。
const fixtureLogTs int64 = 1735689600000

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "service": "tts-server", "version": "0.1.0"})
	})
	mux.HandleFunc("/api/models", func(w http.ResponseWriter, r *http.Request) {
		f.record("GET /api/models")
		breezeWeights := map[string]any{
			"state": "downloading", "downloaded_bytes": 1073741824,
			"total_bytes": 2147483648, "files_done": 3, "files_total": 6,
			"percent": 50.0, "message": "正在下载 model.safetensors",
			"file": "model-00001-of-00002.safetensors", "file_bytes": 536870912, "file_total_bytes": 1073741824,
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
		models := []any{
			map[string]any{
				"id": "stub", "name": "Stub 引擎", "engine": "stub",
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
				"homepage":    "https://github.com/rany2/edge-tts",
				"description": "微软在线语音，需要网络。",
				"languages":   []string{"zh", "en"}, "sample_rate": 24000,
				"voices":  edgeVoiceSpecs(),
				"runtime": map[string]any{"state": "running", "updated_at": 0, "voices": f.edgeVoicesNow()},
				"active":  true, "installed": true, "weights_cached": true,
				"weights": map[string]any{"state": "ready", "downloaded_bytes": 0, "total_bytes": 0},
				"extras":  []string{"edge"},
			},
			map[string]any{
				"id": "breeze-tts-2", "name": "BreezeTTS 2", "engine": "breeze",
				"description": "Breeze 语音模型，需要先下权重。",
				"languages":   []string{"zh"}, "sample_rate": 24000,
				"voices":   []any{map[string]any{"id": "default", "name": "默认"}},
				"repo":     "BreezeBlue/Breeze-TTS-2",
				"homepage": "https://huggingface.co/BreezeBlue/Breeze-TTS-2",
				"runtime":  breezeRuntime,
				"active":   false, "installed": true,
				"extras":         []string{"breeze"},
				"requires_gpu":   true,
				"weights":        breezeWeights,
				"weights_cached": f.breezeIsReady(),
			},
			map[string]any{
				"id": "your-tts", "name": "YourTTS", "engine": "coqui",
				"description": "多说话人零样本克隆，权重非商用（CC BY-NC-ND 4.0）。",
				"languages":   []string{"en", "fr"}, "sample_rate": 16000,
				"voices":  []any{map[string]any{"id": "default", "name": "默认（需要参考音频）"}},
				"repo":    "",
				"clone":   true,
				"runtime": map[string]any{"state": "running", "updated_at": 0, "voices": []string{"default"}},
				"active":  f.cloneIsActive(), "installed": f.cloneIsActive(), "weights_cached": true,
				"extras":    []string{"coqui"},
				"tags":      []string{"coqui", "zero-shot", "non-commercial"},
				"size_hint": "约 1.5 GiB（coqui 官方 release zip）",
				"weights":   map[string]any{"state": "ready", "downloaded_bytes": 0, "total_bytes": 0, "message": "无需下载权重"},
			},
		}
		for _, m := range f.extraModelsSnapshot() {
			models = append(models, m)
		}
		writeJSON(w, map[string]any{
			"models": models,
			"env":    map[string]any{"ready": true, "tool": "uv", "python_version": "3.12.3", "modules": []string{"soundfile"}},
			"active": "edge-tts",
		})
	})
	mux.HandleFunc("/api/logs", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"events": []any{
			map[string]any{"type": "log", "ts": fixtureLogTs, "level": "info", "source": "core", "message": "准备完成"},
		}})
	})
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			f.record("PUT /api/settings")
		}
		writeJSON(w, map[string]any{
			"layout":     map[string]any{"models_dir": nil, "out_dir": nil},
			"models_dir": "C:/tts/models",
			"out_dir":    "C:/tts/out",
			"defaults": map[string]any{
				"models_dir": "C:/data/models", "out_dir": "C:/data/out",
			},
			"root": "C:/data",
		})
	})
	mux.HandleFunc("/api/history", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"out_dir": "C:/tts/out",
			"items": []any{
				map[string]any{
					"file": "edge-1.mp3", "path": "C:/tts/out/edge-1.mp3",
					"audio_url": "/audio/edge-1.mp3", "bytes": 40000,
					"created_at": time.Now().UnixMilli(),
					"model":      "edge-tts", "voice": "zh-CN-XiaoxiaoNeural",
					"text": "你好，世界", "sample_rate": 24000, "duration_ms": 3336,
				},
				map[string]any{
					"file": "stub-1.wav", "path": "C:/tts/out/stub-1.wav",
					"audio_url": "/audio/stub-1.wav", "bytes": 61234,
					"created_at": time.Now().Add(-time.Hour).UnixMilli(),
					"model":      "stub", "voice": "sine",
					"text": "老录音", "sample_rate": 22050, "duration_ms": 1390,
				},
			},
		})
	})
	mux.HandleFunc("/api/history/", func(w http.ResponseWriter, r *http.Request) {
		f.record("DELETE " + r.URL.Path)
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/env/activate", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		group := str(body["venv"])
		f.mu.Lock()
		f.activeGroup = group
		for _, item := range f.groups {
			item["active"] = str(item["name"]) == group
		}
		f.mu.Unlock()
		f.record("POST /api/env/activate venv=" + group)
		writeJSON(w, map[string]any{
			"ok":     true,
			"env":    map[string]any{"ready": true, "tool": "uv", "active_group": group},
			"groups": f.groupList(),
		})
	})
	mux.HandleFunc("/api/python", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"groups": f.groupList(),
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
			"env": map[string]any{
				"ready": true, "tool": "uv", "base_mismatch": false,
				"active_group": f.activeGroupNow(),
			},
		})
	})
	mux.HandleFunc("/api/models/stub/activate", func(w http.ResponseWriter, r *http.Request) {
		f.record("POST /api/models/stub/activate")
		writeJSON(w, map[string]any{"ok": true, "model": "stub", "runtime": map[string]any{"state": "running"}})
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
	mux.HandleFunc("/api/voices", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			// 记下送来的路径：文件选择框那条路要验证「选中的就是你送上去的」
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			added := map[string]any{
				"id": "clone-imported.wav", "name": "imported",
				"path": "C:/data/voices/clone-imported.wav", "size": 32000,
			}
			// 先改状态再记请求：测试一看 requests 就会接着读 /api/voices
			f.addVoice(added)
			f.record("POST /api/voices path=" + str(body["path"]))
			writeJSON(w, added)
			return
		}
		writeJSON(w, map[string]any{"dir": "C:/data/voices", "voices": f.voiceList()})
	})
	mux.HandleFunc("/api/voices/", func(w http.ResponseWriter, r *http.Request) {
		f.dropVoice(filepath.Base(r.URL.Path))
		f.record("DELETE " + r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	})
	// 真后端是异步的：POST 只排队回 202 + job，GET /api/synthesize/{id} 查状态。
	mux.HandleFunc("/api/synthesize", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			f.record("GET /api/synthesize")
			writeJSON(w, map[string]any{"jobs": []any{}, "ok": true})
			return
		}
		f.record("POST /api/synthesize")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.record("synth voice=" + str(body["voice"]) + " ref=" + str(body["ref_audio"]))
		id := f.addSynthJob(str(body["text"]))
		writeJSONStatus(w, http.StatusAccepted, map[string]any{
			"job": map[string]any{"id": id, "model": "stub", "state": "queued", "elapsed_ms": 0},
			"ok":  true,
		})
	})
	mux.HandleFunc("/api/synthesize/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/synthesize/")
		f.record("GET /api/synthesize/" + id)
		if _, ok := f.synthJob(id); !ok {
			writeJSONStatus(w, http.StatusNotFound, map[string]any{"error": "合成任务不存在", "ok": false})
			return
		}
		// synthBlock 没放行 → 还在跑（前端据此画不确定态进度条）
		if f.synthBlock != nil {
			select {
			case <-f.synthBlock:
			default:
				writeJSON(w, map[string]any{"job": map[string]any{
					"id": id, "model": "stub", "state": "running", "elapsed_ms": 1500,
				}, "ok": true})
				return
			}
		}
		writeJSON(w, map[string]any{"job": map[string]any{
			"id": id, "model": "stub", "state": "done", "elapsed_ms": 2000,
			"result": map[string]any{
				"model": "stub", "voice": "sine", "audio_path": "/tmp/out/stub.wav",
				"audio_url": "/audio/stub.wav", "sample_rate": 22050, "duration_ms": 1390,
			},
		}, "ok": true})
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

// defaultGroups 造出「共享环境 + IndexTTS 2 专用环境」两组。
func defaultGroups() []map[string]any {
	return []map[string]any{
		{
			"name": "", "label": "共享环境", "venv_dir": "C:/data/venv",
			"python": "", "models": []string{"stub", "edge-tts", "breeze-tts-2"},
			"active": true, "created": true,
		},
		{
			"name": "indextts2", "label": "IndexTTS 2 专用环境",
			"venv_dir": "C:/data/venvs/indextts2", "python": "3.11",
			"models": []string{"indextts-2"}, "active": false, "created": false,
			"note":    "IndexTTS 2：B 站的情感可控零样本克隆。",
			"problem": "本机没有 python 3.11：先在下面下载一个 3.11，再激活这组",
		},
	}
}

func (f *fixture) groupList() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.groups == nil {
		f.groups = defaultGroups()
	}
	return append([]map[string]any{}, f.groups...)
}

func (f *fixture) activeGroupNow() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.activeGroup
}

func (f *fixture) record(line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, line)
}

// requestList 拷一份请求记录（断言「什么都没发」时用）。
func (f *fixture) requestList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.requests...)
}

// addSynthJob 建一个任务，返回 id。
func (f *fixture) addSynthJob(text string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.synthJobs == nil {
		f.synthJobs = map[string]string{}
	}
	id := "job-" + strconv.Itoa(len(f.synthJobs)+1)
	f.synthJobs[id] = text
	return id
}

// synthJob 查一个任务建过没有。
func (f *fixture) synthJob(id string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	text, ok := f.synthJobs[id]
	return text, ok
}

// seenPrefix 断言「以这个前缀发过请求」，任务 id 事先不知道时用。
func (f *fixture) seenPrefix(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}
	return false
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

// count 数某个请求出现了几次（同一路径可能被连续调用）。
// str 把 JSON 里可能缺失的字段变成字符串，方便断言。
func str(v any) string {
	if text, ok := v.(string); ok {
		return text
	}
	return ""
}

func (f *fixture) count(line string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r == line {
			n++
		}
	}
	return n
}

func writeJSON(w http.ResponseWriter, v any) { writeJSONStatus(w, http.StatusOK, v) }

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// TestAgainstFakeBackend 用假后端跑一遍真实交互：列表 → 激活 → 合成 → 试听。
func TestAgainstFakeBackend(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:Stub 引擎", 5*time.Second)
	app.Find("text:Edge TTS")
	app.Find(`text:/^已启用$/`) // 模型卡上的状态胶囊（筛选胶囊叫「已启用 1」，不算）
	app.Find("text:下载权重 → 启用模型 → 去「合成」说话；启用的模型可以同时有好几个")

	app.Press("id:enable-stub")
	app.WaitUntil(5*time.Second, func() bool { return f.seen("POST /api/models/stub/activate") })

	app.Press("text:试听与参数")
	app.Press("id:synth-sample")
	app.Press("id:synth-run")
	app.WaitUntil(5*time.Second, func() bool { return f.seen("POST /api/synthesize") })
	// 合成是异步的：排队拿到 job id 之后要靠轮询拿结果
	app.WaitUntil(5*time.Second, func() bool { return f.seenPrefix("GET /api/synthesize/") })
	app.WaitFor("text:最近一次合成", 5*time.Second)
	app.Find("text:1.39 秒")
	app.Find("text:stub.wav")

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
	expandCard(t, app, "breeze-tts-2")

	// 第一行按「文件数 → 总体积 → 总百分比」，
	app.Find(`text:/^3.6 文件 · 1.0 GiB /`)
	app.Find("text:正在下载 model.safetensors")
	// 第二行是当前这个文件自己的大小与百分比
	app.Find("text:model-00001-of-00002.safetensors · 512 MiB / 1.0 GiB · 50%")
	// 下载中不能重复点下载
	download := app.Find("id:download-breeze-tts-2")
	app.Find("text:下载中… 50%")
	if !download.Props.Disabled {
		t.Fatal("下载中时「下载」按钮应该是禁用的")
	}

	// 权重没下完就没有「启用」按钮（不是禁用，是压根不渲染）
	if app.Query("id:enable-breeze-tts-2") != nil {
		t.Fatal("权重没下完不该出现「启用」按钮")
	}
	if f.seen("POST /api/models/breeze-tts-2/activate") {
		t.Fatal("权重没下完却发出了激活请求")
	}

	// 下完的模型不受影响
	app.Press("id:enable-stub")
	if !f.seen("POST /api/models/stub/activate") {
		t.Fatal("就绪模型「启用」失效了")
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
	// 按钮 id 会随状态变（下载 → 启用），所以用 Query 轮询而不是 Find
	app.WaitUntil(5*time.Second, func() bool {
		views := app.Query("id:enable-breeze-tts-2")
		return len(views) > 0 && !views[0].Props.Disabled
	})
	app.Press("id:enable-breeze-tts-2")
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
	expandCard(t, app, "breeze-tts-2")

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

// TestSynthPickerOnlyListsEnabled 合成页只列「已启用」的模型；
// 没启用的（哪怕权重下完了）不出现在下拉里。
func TestSynthPickerOnlyListsEnabled(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	app.Press("text:试听与参数")
	app.WaitFor("id:synth-model", 5*time.Second)

	// 只有 edge-tts 是启用的
	app.Press("id:synth-model")
	app.WaitFor("id:pick-edge-tts", 5*time.Second)
	if app.Query("id:pick-breeze-tts-2") != nil {
		t.Fatal("没启用的模型不该出现在下拉里")
	}
	if app.Query("id:pick-stub") != nil {
		t.Fatal("没启用的模型不该出现在下拉里")
	}

	// 选中的模型能直接合成
	app.Press("id:synth-sample")
	app.Press("id:synth-run")
	app.WaitUntil(5*time.Second, func() bool { return f.seen("POST /api/synthesize") })
}

// TestSynthPickerSkipsBlockedEnabled 启用状态是记在盘上的，所以切了环境组以后
// 会出现「已启用但这个组的互斥不让用」的模型：这种不该进合成页的下拉框。
func TestSynthPickerSkipsBlockedEnabled(t *testing.T) {
	f := newFixture(t)
	f.setExtraModels([]map[string]any{{
		"id": "indextts-2", "name": "IndexTTS 2", "engine": "indextts",
		"description": "需要专用环境。",
		"languages":   []string{"zh"}, "sample_rate": 22050,
		"voices":  []any{map[string]any{"id": "default", "name": "默认"}},
		"runtime": map[string]any{"state": "idle", "updated_at": 0, "voices": []string{}},
		// 上次启用的，但当前激活的是共享环境
		"active": true, "installed": true, "weights_cached": true,
		"usable":         false,
		"blocked_reason": "当前激活的是「共享环境」，这个模型在「IndexTTS 2 专用环境」里。",
		"weights":        map[string]any{"state": "ready", "downloaded_bytes": 0, "total_bytes": 0},
	}})
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	app.Press("text:试听与参数")
	app.WaitFor("id:synth-model", 5*time.Second)
	app.Press("id:synth-model")
	app.WaitFor("id:pick-edge-tts", 5*time.Second)
	if app.Query("id:pick-indextts-2") != nil {
		t.Fatal("已启用但本机不能用的模型不该出现在下拉里")
	}
}

// TestSynthesizeShowsProgress 合成期间要有进度条（请求没有百分比，走不确定态）。
func TestSynthesizeShowsProgress(t *testing.T) {
	f := newFixture(t)
	// 让合成卡住，好在「进行中」这一帧抓进度条
	release := make(chan struct{})
	f.synthBlock = release
	t.Cleanup(func() { close(release) })

	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	app.Press("text:试听与参数")
	app.Press("id:synth-sample")
	app.Press("id:synth-run")

	app.WaitFor("id:synth-bar", 5*time.Second)
	// 合成中按钮不可再点
	if v := app.Find("id:synth-run"); !v.Props.Disabled {
		t.Fatal("合成中「合成」按钮应该是禁用的")
	}
}

// TestSettingsPageSaves 设置页把两个目录 PUT 给后端，并显示生效路径。
func TestSettingsPageSaves(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	app.Press("text:权重与产物目录")
	app.WaitFor("text:模型权重与 HuggingFace 缓存（HF_HOME）都存在这里", 5*time.Second)
	app.Find("text:C:/tts/models")
	app.Find("text:C:/data/models")

	app.Press("id:settings-save-settings-models-dir")
	app.WaitUntil(5*time.Second, func() bool { return f.seen("PUT /api/settings") })
	// 保存期间按钮会短暂禁用，等它恢复再点「恢复默认」
	app.WaitUntil(5*time.Second, func() bool { return !app.Find("id:settings-reset").Props.Disabled })
	app.Press("id:settings-reset")
	app.WaitUntil(5*time.Second, func() bool { return f.count("PUT /api/settings") >= 2 })
}

// TestHistoryPage 生成记录：列出、播放、删除。
func TestHistoryPage(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	app.Press("text:播放 · 删除 · 目录")
	app.WaitFor("text:stub-1.wav", 5*time.Second)
	app.Find("text:edge-1.mp3")
	app.Find("text:3.34 秒")
	app.Find("text:你好，世界")
	app.Find("id:history-play-edge-1.mp3")
	app.Press("id:history-delete-stub-1.wav")
	// DELETE 是异步发出的，别按「按下即已到」来断言（跑全量测试时会被时序坑）
	app.WaitUntil(5*time.Second, func() bool { return f.seen("DELETE /api/history/stub-1.wav") })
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
// 需要先把后端编出来（`just build` 或 `just build-go`，产物在 bin/tts-server）。
func TestSpawnRealBackend(t *testing.T) {
	if os.Getenv("TTS_SPAWN_PROBE") == "" {
		t.Skip("设置 TTS_SPAWN_PROBE=1 才会真的拉起 tts-server")
	}
	if bin, ok := findServer(); !ok {
		t.Fatalf("没找到 tts-server（先 `just build-go`，产物在 bin/）")
	} else {
		t.Logf("使用后端 %s", bin)
	}
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:Stub 合成器", 3*time.Minute)
	app.Find("text:后端已就绪")
}

// TestCloneVoiceOnlyForCloneModels 只有清单里 clone = true 的模型才露出「克隆音色」。
func TestCloneVoiceOnlyForCloneModels(t *testing.T) {
	f := newFixture(t)
	f.setCloneActive(true)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("text:试听与参数")
	app.WaitFor("id:synth-model", 5*time.Second)

	// 默认选中的是 edge-tts（不能克隆）：没有克隆区
	app.Find("id:synth-run")
	if app.Query("id:clone-import") != nil {
		t.Fatal("不能克隆的模型不该出现克隆区")
	}

	// 换到 your-tts：出现克隆区 + 参考音频库里的那一条
	app.Press("id:synth-model")
	app.Press("id:pick-your-tts")
	app.WaitFor("id:clone-import", 5*time.Second)
	app.WaitUntil(5*time.Second, func() bool { return app.Query("id:clone-clone-demo.wav") != nil })
	app.Find("text:克隆音色 demo（4.2s）")
}

// TestCloneVoiceSynthesize 选了克隆音色之后：合成请求带 ref_audio、不带内置音色；
// 换回内置音色则反之。
func TestCloneVoiceSynthesize(t *testing.T) {
	f := newFixture(t)
	f.setCloneActive(true)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("text:试听与参数")
	app.Press("id:synth-model")
	app.Press("id:pick-your-tts")
	app.WaitUntil(5*time.Second, func() bool { return app.Query("id:clone-clone-demo.wav") != nil })

	// 选中参考音频：音色下拉被锁，合成时只带 ref_audio
	app.Press("id:clone-clone-demo.wav")
	app.Press("id:synth-sample")
	app.Press("id:synth-run")
	app.WaitUntil(5*time.Second, func() bool {
		return f.seen("synth voice= ref=clone-demo.wav")
	})
	// 异步任务：结果卡片出现 = 这一次真的跑完了，按钮才重新可点
	app.WaitFor("text:最近一次合成", 5*time.Second)

	// 点「不用克隆」：回到内置音色
	app.Press("id:clone-clear")
	app.Press("id:synth-run")
	app.WaitUntil(5*time.Second, func() bool {
		return f.seen("synth voice=default ref=")
	})
}

// TestSynthVoiceFollowsModel 换模型时音色必须跟着换。
//
// 之前只有合成页的下拉里切模型才会重算音色：启动时音色是空的，
// 合成请求里干脆没有 voice 字段，后端用自己的默认音色——听起来就像
// 「模型换了，声音没换」。
func TestSynthVoiceFollowsModel(t *testing.T) {
	f := newFixture(t)
	f.setCloneActive(true)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("id:nav-synth")
	app.WaitFor("id:synth-model", 5*time.Second)

	// 启动就落在 edge-tts 上：不用点音色，第一个音色自动就位
	app.Press("id:synth-sample")
	app.Press("id:synth-run")
	app.WaitUntil(5*time.Second, func() bool {
		return f.seen("synth voice=zh-CN-XiaoxiaoNeural ref=")
	})
	app.WaitFor("text:最近一次合成", 5*time.Second)

	// 切到 your-tts：音色跟着变成这个模型的第一个
	app.Press("id:synth-model")
	app.WaitFor("id:pick-your-tts", 5*time.Second)
	app.Press("id:pick-your-tts")
	app.Settle()
	app.Press("id:synth-run")
	app.WaitUntil(5*time.Second, func() bool {
		return f.seen("synth voice=default ref=")
	})
}

// TestSynthVoiceChipsFollowModel 合成页那排音色胶囊要跟着模型换。
//
// 场景就是用户看到的那一幕：从 edge-tts 切到 your-tts，模型名变了、
// 克隆区也出来了，可音色还挂着 edge-tts 的 zh-CN-XiaoxiaoNeural——
// 因为那排胶囊是 Show 里拼死的静态节点，Show 只在条件翻转时重建，
// 换模型时条件一直为真，列表就冻在旧模型上了。
func TestSynthVoiceChipsFollowModel(t *testing.T) {
	f := newFixture(t)
	f.setCloneActive(true)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("id:nav-synth")
	app.WaitFor("id:synth-model", 5*time.Second)
	app.Find("text:zh-CN-XiaoxiaoNeural")

	app.Press("id:synth-model")
	app.WaitFor("id:pick-your-tts", 5*time.Second)
	app.Press("id:pick-your-tts")
	app.Settle()
	if app.Query("text:zh-CN-XiaoxiaoNeural") != nil {
		t.Fatal("切到 your-tts 之后不该还挂着 edge-tts 的音色")
	}
	app.Find("text:default")

	// 切回来也得跟着回去
	app.Press("id:synth-model")
	app.WaitFor("id:pick-edge-tts", 5*time.Second)
	app.Press("id:pick-edge-tts")
	app.Settle()
	app.Find("text:zh-CN-XiaoxiaoNeural")
}

// TestSynthVoiceClampsOnRefresh 模型没换、但它报上来的音色变了：
// 旧音色已经不在这份列表里，得落回第一个，不能拿着一个不存在的音色去合成。
func TestSynthVoiceClampsOnRefresh(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("id:nav-synth")
	app.WaitFor("id:synth-model", 5*time.Second)

	// worker 后来只报了一个别的音色（晓晓没了）；轮询 2s 一次，等它自己刷新
	f.setEdgeVoices("zh-CN-YunxiNeural")
	app.WaitUntil(10*time.Second, func() bool { return app.Query("text:zh-CN-YunxiNeural") != nil })

	app.Press("id:synth-sample")
	app.Press("id:synth-run")
	app.WaitUntil(5*time.Second, func() bool {
		return f.seen("synth voice=zh-CN-YunxiNeural ref=")
	})
}

// TestCloneVoiceImport 桌面壳没有音频选择器：粘贴路径 + 导入，走 POST /api/voices。
func TestCloneVoiceImport(t *testing.T) {
	f := newFixture(t)
	f.setCloneActive(true)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("text:试听与参数")
	app.Press("id:synth-model")
	app.Press("id:pick-your-tts")
	app.WaitFor("id:clone-import", 5*time.Second)

	app.Type("id:clone-path", "D:/ref.wav")
	app.Press("id:clone-import")
	app.WaitUntil(5*time.Second, func() bool { return f.seen("POST /api/voices path=D:/ref.wav") })
	// 导入完自动选中刚进来的那条
	app.WaitUntil(5*time.Second, func() bool { return app.Query("id:clone-clone-imported.wav") != nil })

	app.Press("id:clone-del-clone-imported.wav")
	app.WaitUntil(5*time.Second, func() bool {
		return f.seen("DELETE /api/voices/clone-imported.wav")
	})
}

// TestCloneVoiceRecord 「录制声音」不弹任何东西：点一下开始录（按钮变「停止录音」），
// 再点一下停下来 —— 录好的 wav 走和「导入路径」同一条路入库并自动选中。
func TestCloneVoiceRecord(t *testing.T) {
	f := newFixture(t)
	f.setCloneActive(true)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")
	// 测试里别真去占麦克风：录音换成写一段静音 wav
	t.Setenv("TTS_NO_RECORD", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("text:试听与参数")
	app.Press("id:synth-model")
	app.Press("id:pick-your-tts")
	app.WaitFor("id:clone-record", 5*time.Second)

	app.Press("id:clone-record")
	// 录起来了要看得见：按钮变成「停止录音」
	app.WaitFor("text:停止录音", 5*time.Second)
	time.Sleep(300 * time.Millisecond) // 让「已录 N 秒」的心跳至少走一轮

	app.Press("id:clone-record")
	// 录完的临时 wav 交给后端入库
	app.WaitUntil(5*time.Second, func() bool {
		for _, line := range f.requestList() {
			if strings.HasPrefix(line, "POST /api/voices path=") && strings.Contains(line, "tts-rec-") {
				return true
			}
		}
		return false
	})
	// 入库之后自动选中新那条，按钮也回到「录制」
	app.WaitUntil(5*time.Second, func() bool { return app.Query("id:clone-clone-imported.wav") != nil })
	app.WaitFor("text:已导入参考音频：imported", 5*time.Second)
	app.WaitFor("text:录制声音", 5*time.Second)
}

// TestCloneRefTextFollowsVoice 参考文本跟着各自的取样走。
//
// 之前只有一个 refText 输入框：从 A 切到 B，A 的文本还留在框里，克隆出来的
// 就"变成别人"了。现在每条取样各记各的，切回去还在。
func TestCloneRefTextFollowsVoice(t *testing.T) {
	f := newFixture(t)
	f.setCloneActive(true)
	f.addVoice(map[string]any{
		"id": "clone-second.wav", "name": "第二条", "duration_ms": 3000,
		"path": "C:/data/voices/clone-second.wav", "size": 40000,
	})
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("text:试听与参数")
	app.Press("id:synth-model")
	app.Press("id:pick-your-tts")
	app.WaitFor("id:clone-clone-second.wav", 5*time.Second)

	// A：填上 A 的文本
	app.Press("id:clone-clone-demo.wav")
	app.WaitFor("id:clone-ref-text", 5*time.Second)
	app.Type("id:clone-ref-text", "这是 A 说的那句话")
	app.Find("text:这是 A 说的那句话")

	// 切到 B：框里不能残留 A 的文本
	app.Press("id:clone-clone-second.wav")
	app.WaitForGone("text:这是 A 说的那句话", 5*time.Second)

	// 切回 A：文本要回来（不用重打）
	app.Press("id:clone-clone-demo.wav")
	app.WaitFor("text:这是 A 说的那句话", 5*time.Second)
}

// TestCloneVoicePickFile 「选择音频文件…」弹系统对话框：选中的路径原样送给后端，
// 不是 wav 也没关系（转码在后端做），回来之后自动选中刚入库的那条。
func TestCloneVoicePickFile(t *testing.T) {
	f := newFixture(t)
	f.setCloneActive(true)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	stubPick(t, "E:/录音/访谈 片段.mp3", nil)

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("text:试听与参数")
	app.Press("id:synth-model")
	app.Press("id:pick-your-tts")
	app.WaitFor("id:clone-pick", 5*time.Second)

	app.Press("id:clone-pick")
	// 路径带空格和中文，不能被「顺手处理」掉
	app.WaitUntil(5*time.Second, func() bool {
		return f.seen("POST /api/voices path=E:/录音/访谈 片段.mp3")
	})
	app.WaitUntil(5*time.Second, func() bool { return app.Query("id:clone-clone-imported.wav") != nil })
	app.Find("text:已导入参考音频：imported")
}

// TestCloneVoicePickCancel 在对话框里点「取消」：不发请求、不报错、按钮恢复。
func TestCloneVoicePickCancel(t *testing.T) {
	f := newFixture(t)
	f.setCloneActive(true)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	stubPick(t, "", nil)

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("text:试听与参数")
	app.Press("id:synth-model")
	app.Press("id:pick-your-tts")
	app.WaitFor("id:clone-pick", 5*time.Second)

	app.Press("id:clone-pick")
	// 按钮从「选择中…」退回来（text: 是子串匹配，得挑唯一的那句）
	app.WaitForGone("text:选择中…", 5*time.Second)
	time.Sleep(300 * time.Millisecond) // 给可能多跑的请求留点时间
	for _, line := range f.requestList() {
		if strings.HasPrefix(line, "POST /api/voices") {
			t.Fatalf("取消选择不该发导入请求，实际 %v", f.requestList())
		}
	}
}

// TestCloneVoicePickError 选择框开不起来（非 Windows 平台）时要说人话，别静默。
func TestCloneVoicePickError(t *testing.T) {
	f := newFixture(t)
	f.setCloneActive(true)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	stubPick(t, "", errors.New("这个平台还没有系统文件选择框，请把音频路径粘到下面的输入框里"))

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("text:试听与参数")
	app.Press("id:synth-model")
	app.Press("id:pick-your-tts")
	app.WaitFor("id:clone-pick", 5*time.Second)

	app.Press("id:clone-pick")
	app.WaitUntil(5*time.Second, func() bool {
		return len(app.Query("text:这个平台还没有系统文件选择框")) >= 1
	})
}

// stubPick 把系统文件选择框换成「必定返回这个路径」。
func stubPick(t *testing.T, path string, err error) {
	t.Helper()
	orig := pickAudioFile
	pickAudioFile = func(string) (string, error) { return path, err }
	t.Cleanup(func() { pickAudioFile = orig })
}

// TestModelCardCollapses 模型卡默认收起（只有三行：名字 / 引擎+状态 / 一句话描述），
// 点标题或「详情」才展开仓库、权重、tags，再点收起。
func TestModelCardCollapses(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	// 收起时：三行都在，详情里的东西都不在
	app.Find("text:YourTTS")
	app.Find("text:多说话人零样本克隆，权重非商用（CC BY-NC-ND 4.0）。")
	app.Find("id:expand-your-tts")
	if app.Query("text:non-commercial") != nil {
		t.Fatal("收起的卡片不该露出 tags")
	}
	if app.Query("text:（本地）") != nil {
		t.Fatal("收起的卡片不该露出仓库行")
	}

	// 点标题也能展开
	app.Press("id:toggle-your-tts")
	app.WaitFor("id:collapse-your-tts", 5*time.Second)
	app.Find("text:non-commercial")
	app.Find("text:（本地）")

	// 「收起」再回到三行
	app.Press("id:collapse-your-tts")
	app.WaitFor("id:expand-your-tts", 5*time.Second)
	app.WaitUntil(5*time.Second, func() bool { return app.Query("text:non-commercial") == nil })
}

// TestEnvGroupSwitcher 「Python 环境」页要能切环境组：切到 IndexTTS 2 之后
// 别的组的模型集体不可用（那次断言在后端测试里），桌面这边只钉交互。
func TestEnvGroupSwitcher(t *testing.T) {
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("id:nav-python")
	app.WaitFor("id:group-indextts2", 5*time.Second)

	// 两组都在，共享环境默认是激活态
	app.Find("text:共享环境")
	app.Find("text:IndexTTS 2 专用环境")
	app.Find(`text:/^python 3\.11 · venv 未建 · C:\/data\/venvs\/indextts2$/`)
	// 缺解释器的时候要把「为什么要先下载 3.11」写出来
	app.Find("text:/本机没有 python 3.11/")

	app.Press("id:group-indextts2")
	app.WaitUntil(5*time.Second, func() bool {
		return f.seen("POST /api/env/activate venv=indextts2")
	})
	// 切完这一组变「已激活」，按钮消失
	app.WaitFor("text:已激活", 5*time.Second)
	app.WaitUntil(5*time.Second, func() bool { return app.Query("id:group-shared") != nil })

	app.Press("id:group-shared")
	app.WaitUntil(5*time.Second, func() bool {
		return f.seen("POST /api/env/activate venv=")
	})
}

// TestEnvGroupsHiddenWhenSingle 只有一个共享环境时不该出现切换器（别让普通用户
// 看到一个没用的「用这组」）。
func TestEnvGroupsHiddenWhenSingle(t *testing.T) {
	f := newFixture(t)
	f.mu.Lock()
	f.groups = []map[string]any{{
		"name": "", "label": "共享环境", "venv_dir": "C:/data/venv",
		"models": []string{"stub"}, "active": true, "created": true,
	}}
	f.mu.Unlock()
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	app.Press("id:nav-python")
	app.WaitFor("text:虚拟环境", 5*time.Second)
	if app.Query("text:环境组") != nil {
		t.Fatal("只有一组时不该显示环境组切换器")
	}
	if app.Query("id:group-indextts2") != nil {
		t.Fatal("不该渲染不存在的组")
	}
}
