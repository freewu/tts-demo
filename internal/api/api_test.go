package api

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluefrog/tts-manager/internal/core"
	"github.com/bluefrog/tts-manager/internal/models"
)

// testWAV 造一段 16bit 单声道 PCM wav（16 kHz）。
func testWAV(seconds int) []byte {
	const rate = 16000
	data := make([]byte, seconds*rate*2)
	out := make([]byte, 0, 44+len(data))
	put32 := func(v uint32) {
		out = append(out, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
	}
	put16 := func(v uint16) { out = append(out, byte(v), byte(v>>8)) }
	out = append(out, "RIFF"...)
	put32(uint32(36 + len(data)))
	out = append(out, "WAVEfmt "...)
	put32(16)
	put16(1)
	put16(1)
	put32(rate)
	put32(rate * 2)
	put16(2)
	put16(16)
	out = append(out, "data"...)
	put32(uint32(len(data)))
	return append(out, data...)
}

func newServer(t *testing.T) *Server {
	t.Helper()
	// 预热探测会打网络，测试里一律关掉
	t.Setenv("TTS_NO_PREWARM", "1")
	root := t.TempDir()
	c, err := core.InitWith(&root)
	if err != nil {
		t.Fatalf("InitWith: %v", err)
	}
	return New(c)
}

func do(t *testing.T, s *Server, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON（%d）：%s", rec.Code, rec.Body.String())
	}
	return out
}

func TestHealth(t *testing.T) {
	rec := do(t, newServer(t), http.MethodGet, "/api/health", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if body["ok"] != true || body["service"] != "tts-server" {
		t.Fatalf("health 响应不对：%v", body)
	}
}

// visibleSpecs 数出清单里会出现在 /api/models 上的条目（hidden 的不算）。
func visibleSpecs(specs []models.ModelSpec) int {
	n := 0
	for _, spec := range specs {
		if !spec.Hidden {
			n++
		}
	}
	return n
}

func TestListModelsShape(t *testing.T) {
	s := newServer(t)
	rec := do(t, s, http.MethodGet, "/api/models", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)

	models, ok := body["models"].([]any)
	if !ok || len(models) != visibleSpecs(s.Core.Catalog.All()) {
		t.Fatalf("models 数量不对：%v", body["models"])
	}
	first, _ := models[0].(map[string]any)
	for _, key := range []string{"id", "name", "engine", "runtime", "weights", "installed"} {
		if _, ok := first[key]; !ok {
			t.Fatalf("模型条目缺字段 %s：%v", key, first)
		}
	}
	weights, _ := first["weights"].(map[string]any)
	if weights["state"] == "" {
		t.Fatalf("weights.state 不应为空：%v", weights)
	}
	if _, ok := body["env"]; !ok {
		t.Fatal("缺 env")
	}
	if active, ok := body["active_models"].([]any); !ok || len(active) != 0 {
		t.Fatalf("刚启动不该有启用中的模型：%v", body["active_models"])
	}
}

func TestGetModel(t *testing.T) {
	s := newServer(t)
	if rec := do(t, s, http.MethodGet, "/api/models/kokoro-82m", ""); rec.Code != http.StatusOK {
		t.Fatalf("已知模型应 200，得到 %d：%s", rec.Code, rec.Body.String())
	}
	rec := do(t, s, http.MethodGet, "/api/models/nope", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知模型应 404，得到 %d", rec.Code)
	}
	if body := decode(t, rec); body["ok"] != false || body["error"] == "" {
		t.Fatalf("错误响应格式不对：%v", body)
	}
}

func TestActivateGating(t *testing.T) {
	s := newServer(t)
	// 权重没下完 → 409（不是 500）
	rec := do(t, s, http.MethodPost, "/api/models/breeze-tts-2/activate", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("权重没就绪应 409，得到 %d：%s", rec.Code, rec.Body.String())
	}
	if body := decode(t, rec); !strings.Contains(body["error"].(string), "还不能激活") {
		t.Fatalf("409 消息应说明原因：%v", body)
	}
	// 未知模型 → 404
	if rec := do(t, s, http.MethodPost, "/api/models/nope/activate", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("未知模型应 404，得到 %d：%s", rec.Code, rec.Body.String())
	}
	// 没有权重的模型直接放行（这里不真的起 worker，只验证门禁这一层）
	if rec := do(t, s, http.MethodPost, "/api/models/nope/prepare", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("准备未知模型应 404，得到 %d", rec.Code)
	}
}

func TestSynthesizeValidation(t *testing.T) {
	s := newServer(t)
	rec := do(t, s, http.MethodPost, "/api/synthesize", `{"model":"kokoro-82m","text":"  "}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空文本应 400，得到 %d：%s", rec.Code, rec.Body.String())
	}
	rec = do(t, s, http.MethodPost, "/api/synthesize", `{"text":"你好"}`)
	if rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
		t.Fatalf("没给模型应该被拒绝，得到 %d：%s", rec.Code, rec.Body.String())
	}
	rec = do(t, s, http.MethodPost, "/api/synthesize", `{bad json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应 400，得到 %d", rec.Code)
	}
	rec = do(t, s, http.MethodPost, "/api/synthesize", `{"model":"nope","text":"你好"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知模型应 404，得到 %d：%s", rec.Code, rec.Body.String())
	}
}

// 合成是异步的：POST 只排队（202 + job id），GET /api/synthesize/{id} 查状态。
//
// 同步接口在长文本上会挂十几分钟，浏览器 / 代理 / 桌面壳的 http.Client
// 谁先到超时谁就掐连接，用户看到「合成失败」，其实模型还在跑。
func TestSynthesizeQueuesJob(t *testing.T) {
	s := newServer(t)
	s.Core.SetSynthRunner(func(core.SynthRequest) (core.SynthResponse, error) {
		return core.SynthResponse{
			Model:      "kokoro-82m",
			AudioPath:  "/tmp/out.wav",
			AudioURL:   "/audio/out.wav",
			SampleRate: 24000,
			Duration:   1234,
		}, nil
	})

	rec := do(t, s, http.MethodPost, "/api/synthesize", `{"model":"kokoro-82m","text":"你好"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("排队应该 202，得到 %d：%s", rec.Code, rec.Body.String())
	}
	job, _ := decode(t, rec)["job"].(map[string]any)
	id, _ := job["id"].(string)
	if id == "" {
		t.Fatalf("202 里应该带任务 id：%s", rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/api/synthesize/"+id {
		t.Fatalf("Location = %q，想要 /api/synthesize/%s", loc, id)
	}

	// 轮询到完成
	var state string
	var result map[string]any
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rec = do(t, s, http.MethodGet, "/api/synthesize/"+id, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("查任务应该 200，得到 %d：%s", rec.Code, rec.Body.String())
		}
		job, _ := decode(t, rec)["job"].(map[string]any)
		state, _ = job["state"].(string)
		if state == core.JobDone || state == core.JobFailed {
			result, _ = job["result"].(map[string]any)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if state != core.JobDone {
		t.Fatalf("任务状态 = %q，想要 done", state)
	}
	if result == nil || result["audio_url"] != "/audio/out.wav" {
		t.Fatalf("完成的任务应该带 result：%+v", result)
	}

	// 列表里也能查到（桌面壳重启后靠它看到还在跑的）
	rec = do(t, s, http.MethodGet, "/api/synthesize?limit=5", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("任务列表应该 200，得到 %d", rec.Code)
	}
	jobs, _ := decode(t, rec)["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("任务列表应该有 1 条，得到 %d", len(jobs))
	}

	// 不存在的 id → 404（不是 500，也不是空 200）
	rec = do(t, s, http.MethodGet, "/api/synthesize/nope", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知任务应该 404，得到 %d：%s", rec.Code, rec.Body.String())
	}
}

// 排队前的参数错还是立刻 400/404：不能让用户「排队成功、后台才失败」。
func TestSynthesizeQueueKeepsValidation(t *testing.T) {
	s := newServer(t)
	rec := do(t, s, http.MethodPost, "/api/synthesize", `{"model":"kokoro-82m","text":"   "}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空文本应该 400，得到 %d：%s", rec.Code, rec.Body.String())
	}
	if jobs := s.Core.SynthJobs(10); len(jobs) != 0 {
		t.Fatalf("被拒绝的请求不该进任务列表，得到 %d 条", len(jobs))
	}
}

func TestSettingsRoundtrip(t *testing.T) {
	s := newServer(t)
	rec := do(t, s, http.MethodGet, "/api/settings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := decode(t, rec)
	if body["models_dir"] != s.Core.Paths.ModelsDir() || body["out_dir"] != s.Core.Paths.OutDir() {
		t.Fatalf("设置页初值不对：%v", body)
	}
	if _, ok := body["defaults"].(map[string]any); !ok {
		t.Fatalf("缺 defaults：%v", body)
	}

	outDir := t.TempDir()
	payload := `{"out_dir":"` + strings.ReplaceAll(outDir, `\`, `\\`) + `"}`
	rec = do(t, s, http.MethodPut, "/api/settings", payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("改设置应 200，得到 %d：%s", rec.Code, rec.Body.String())
	}
	if got := s.Core.Paths.OutDir(); got != outDir {
		t.Fatalf("产物目录没生效：%s != %s", got, outDir)
	}

	// 相对路径当参数错误处理
	rec = do(t, s, http.MethodPut, "/api/settings", `{"out_dir":"relative/audio"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("相对路径应 400，得到 %d：%s", rec.Code, rec.Body.String())
	}
	// 空串恢复默认
	if rec := do(t, s, http.MethodPut, "/api/settings", `{"out_dir":""}`); rec.Code != http.StatusOK {
		t.Fatalf("恢复默认应 200，得到 %d", rec.Code)
	}
	if s.Core.Paths.OutDir() != s.Core.Paths.DefaultOutDir() {
		t.Fatalf("没恢复默认产物目录：%s", s.Core.Paths.OutDir())
	}
}

func TestHistoryEmptyAndDeleteValidation(t *testing.T) {
	s := newServer(t)
	rec := do(t, s, http.MethodGet, "/api/history?limit=5", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := decode(t, rec)
	if items, ok := body["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("空产物目录应返回空数组（不是 null）：%v", body["items"])
	}
	if body["out_dir"] != s.Core.Paths.OutDir() {
		t.Fatalf("out_dir 不对：%v", body["out_dir"])
	}
	for _, name := range []string{"notes.txt", "..%2Fsecret.wav"} {
		if rec := do(t, s, http.MethodDelete, "/api/history/"+name, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("非法文件名 %q 应 400，得到 %d：%s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestAudioServing(t *testing.T) {
	s := newServer(t)
	if rec := do(t, s, http.MethodGet, "/audio/none.wav", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在的音频应 404，得到 %d", rec.Code)
	}
}

func TestFallbackPageWhenNoWebDist(t *testing.T) {
	rec := do(t, newServer(t), http.MethodGet, "/", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "TTS Manager") {
		t.Fatalf("占位页内容不对：%s", rec.Body.String())
	}
}

func TestCORSPreflight(t *testing.T) {
	rec := do(t, newServer(t), http.MethodOptions, "/api/models", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("预检应 204，得到 %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("缺 CORS 头：%v", rec.Header())
	}
}

func TestLogsEndpoint(t *testing.T) {
	s := newServer(t)
	s.Core.Events.Info("test", "一条日志")
	rec := do(t, s, http.MethodGet, "/api/logs?limit=10", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := decode(t, rec)
	events, ok := body["events"].([]any)
	if !ok || len(events) == 0 {
		t.Fatalf("应该有日志事件：%v", body["events"])
	}
}

func TestSSEStreamsRecentEvents(t *testing.T) {
	s := newServer(t)
	s.Core.Events.Info("test", "SSE 你好")

	rec := newSyncRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/events", nil)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	req = req.WithContext(ctx)

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handler().ServeHTTP(rec, req)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if strings.Contains(rec.body(), "SSE 你好") {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("SSE 流里没看到刚发的日志：%q", rec.body())
		}
		time.Sleep(10 * time.Millisecond)
	}

	header := rec.Header()
	if ct := header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if body := rec.body(); !strings.Contains(body, "event: event") {
		t.Fatalf("SSE 帧格式不对：%q", body)
	}

	// 客户端断开 → 处理器返回
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("客户端断开后 SSE 处理器没退出")
	}
}

// syncRecorder 是并发安全的 ResponseRecorder（SSE 处理器在另一个 goroutine 里写）。
type syncRecorder struct {
	mu     sync.Mutex
	header http.Header
	buf    bytes.Buffer
}

func newSyncRecorder() *syncRecorder { return &syncRecorder{header: http.Header{}} }

func (r *syncRecorder) Header() http.Header { return r.header }

func (r *syncRecorder) Write(payload []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(payload)
}

func (r *syncRecorder) WriteHeader(int) {}

func (r *syncRecorder) Flush() {}

func (r *syncRecorder) body() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}

func TestVoicesEndpoints(t *testing.T) {
	s := newServer(t)

	rec := do(t, s, http.MethodGet, "/api/voices", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("空库应该 200，得到 %d：%s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if list, ok := body["voices"].([]any); !ok || len(list) != 0 {
		t.Fatalf("空库应该返回空数组，实际 %v", body["voices"])
	}
	if body["dir"] != s.Core.Paths.VoicesDir() {
		t.Fatalf("dir = %v, 想要 %v", body["dir"], s.Core.Paths.VoicesDir())
	}

	// multipart 上传（web 端）
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", "我的录音.wav")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(testWAV(1)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/voices", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	upload := httptest.NewRecorder()
	s.Handler().ServeHTTP(upload, req)
	if upload.Code != http.StatusOK {
		t.Fatalf("上传应该 200，得到 %d：%s", upload.Code, upload.Body.String())
	}
	saved := decode(t, upload)
	id, _ := saved["id"].(string)
	if id == "" {
		t.Fatalf("上传结果里应该有 id：%v", saved)
	}
	if saved["name"] != "我的录音" {
		t.Fatalf("展示名应该来自原始文件名，实际 %v", saved["name"])
	}

	// 列表里能看到
	body = decode(t, do(t, s, http.MethodGet, "/api/voices", ""))
	if list, _ := body["voices"].([]any); len(list) != 1 {
		t.Fatalf("列表里应该有一条，实际 %v", body["voices"])
	}

	// 试听：GET /api/voices/{id}/audio 就是那段音频本身（前端 <audio src> 用）
	rec = do(t, s, http.MethodGet, "/api/voices/"+id+"/audio", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("试听应该 200，得到 %d：%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/wav" {
		t.Fatalf("Content-Type 应该是 audio/wav，实际 %q", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), testWAV(1)) {
		t.Fatalf("试听返回的不是入库的那段音频（%d 字节）", rec.Body.Len())
	}

	// 删掉
	rec = do(t, s, http.MethodDelete, "/api/voices/"+id, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("删除应该 204，得到 %d：%s", rec.Code, rec.Body.String())
	}
	body = decode(t, do(t, s, http.MethodGet, "/api/voices", ""))
	if list, _ := body["voices"].([]any); len(list) != 0 {
		t.Fatalf("删完应该空了，实际 %v", body["voices"])
	}

	// 再删一次：404
	rec = do(t, s, http.MethodDelete, "/api/voices/"+id, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("重复删除应该 404，得到 %d", rec.Code)
	}

	// 试听一个不存在的：404（别把 voices 目录拼出一个越界的路径出去）
	rec = do(t, s, http.MethodGet, "/api/voices/nope.wav/audio", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("试听不存在的文件应该 404，得到 %d", rec.Code)
	}
	rec = do(t, s, http.MethodGet, "/api/voices/..%2F..%2Fstate.toml/audio", "")
	if rec.Code == http.StatusOK {
		t.Fatalf("目录穿越应该被挡住，实际 200")
	}
}

func TestVoiceImportByPath(t *testing.T) {
	s := newServer(t)
	src := filepath.Join(t.TempDir(), "ref.wav")
	if err := os.WriteFile(src, testWAV(1), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := do(t, s, http.MethodPost, "/api/voices", `{"path":`+strconv.Quote(src)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("按路径导入应该 200，得到 %d：%s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if body["name"] != "ref" {
		t.Fatalf("导入后的展示名应该是 ref，实际 %v", body["name"])
	}

	rec = do(t, s, http.MethodPost, "/api/voices", `{"path":"/nope/ref.wav"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("路径不存在应该 400，得到 %d：%s", rec.Code, rec.Body.String())
	}

	// 认不出的格式：别等到转码那一步才报，400 里要说清支持什么
	txt := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(txt, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = do(t, s, http.MethodPost, "/api/voices", `{"path":`+strconv.Quote(txt)+`}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("txt 应该 400，得到 %d：%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "认不出") {
		t.Fatalf("拒绝原因里应该说明格式不支持：%s", rec.Body.String())
	}
}

func TestSynthesizeRefAudioGating(t *testing.T) {
	s := newServer(t)
	// kokoro 不接受参考音频：给了 ref_audio 要明确拒绝
	rec := do(t, s, http.MethodPost, "/api/synthesize",
		`{"model":"kokoro-82m","text":"你好","ref_audio":"clone-abc.wav"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("不能克隆的模型应该 400，得到 %d：%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "xtts-v2") {
		t.Fatalf("拒绝原因里应该提示能克隆的模型：%s", rec.Body.String())
	}
}

// /api/env/activate 是「换环境」的唯一入口：切过去之后模型列表要跟着变。
func TestEnvActivateSwitchesGroup(t *testing.T) {
	s := newServer(t)

	rec := do(t, s, http.MethodGet, "/api/env", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/env = %d: %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	groups, _ := body["groups"].([]any)
	if len(groups) < 2 {
		t.Fatalf("应该列出共享环境 + IndexTTS 2 专用环境：%v", body["groups"])
	}

	// 切到 IndexTTS 2 的专用环境
	rec = do(t, s, http.MethodPost, "/api/env/activate", `{"venv":"indextts2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("激活失败 = %d: %s", rec.Code, rec.Body.String())
	}
	env, _ := decode(t, rec)["env"].(map[string]any)
	if env == nil {
		t.Fatal("响应里应该带 env")
	}
	if got := s.Core.ActiveEnvGroup(); got != "indextts2" {
		t.Fatalf("ActiveEnvGroup = %q", got)
	}

	// 共享环境的模型现在不可用，IndexTTS 2 自己可用
	var breeze, index map[string]any
	for _, item := range s.Core.Models(false) {
		switch item.ID {
		case "breeze-tts-2":
			breeze = map[string]any{"usable": item.Usable, "why": item.BlockedReason}
		case "indextts-2":
			index = map[string]any{"usable": item.Usable, "why": item.BlockedReason}
		}
	}
	if breeze == nil || index == nil {
		t.Fatalf("清单里应该有 breeze-tts-2 和 indextts-2：%v", breeze)
	}
	if breeze["usable"] == true {
		t.Fatalf("激活 IndexTTS 2 后 breeze 应该不可用：%v", breeze)
	}
	if !strings.Contains(breeze["why"].(string), "专用环境") {
		t.Fatalf("原因要说明环境冲突：%v", breeze["why"])
	}
	if index["usable"] != true {
		t.Fatalf("IndexTTS 2 自己不该被自己的环境拦住：%v", index)
	}

	// 切回共享环境
	if rec := do(t, s, http.MethodPost, "/api/env/activate", `{"venv":""}`); rec.Code != http.StatusOK {
		t.Fatalf("切回共享环境失败 = %d: %s", rec.Code, rec.Body.String())
	}
	if got := s.Core.ActiveEnvGroup(); got != "" {
		t.Fatalf("切回后 ActiveEnvGroup = %q", got)
	}
}

func TestEnvActivateRejectsUnknownGroup(t *testing.T) {
	s := newServer(t)
	rec := do(t, s, http.MethodPost, "/api/env/activate", `{"venv":"ghost"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未知组应该 400，got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "ghost") {
		t.Fatalf("错误里要带上组名：%s", rec.Body.String())
	}

	rec = do(t, s, http.MethodPost, "/api/env/activate", `not json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("坏 JSON 应该 400，got %d", rec.Code)
	}
}

// /api/python 也要带上 groups：桌面「Python 环境」页用它画切换器。
func TestPythonReportCarriesGroups(t *testing.T) {
	s := newServer(t)
	body := decode(t, do(t, s, http.MethodGet, "/api/python", ""))
	if _, ok := body["groups"].([]any); !ok {
		t.Fatalf("/api/python 应该返回 groups：%v", body)
	}
	env, _ := body["env"].(map[string]any)
	if env == nil {
		t.Fatal("/api/python 应该返回 env")
	}
	if _, ok := env["venv_python"]; !ok && env["message"] == "" {
		t.Fatalf("env 结构不对：%v", env)
	}
}
