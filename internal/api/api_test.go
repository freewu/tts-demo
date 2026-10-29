package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluefrog/tts-manager/internal/core"
)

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

func TestListModelsShape(t *testing.T) {
	s := newServer(t)
	rec := do(t, s, http.MethodGet, "/api/models", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)

	models, ok := body["models"].([]any)
	if !ok || len(models) != len(s.Core.Catalog.All()) {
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
	if rec := do(t, s, http.MethodGet, "/api/models/mock", ""); rec.Code != http.StatusOK {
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
	rec := do(t, s, http.MethodPost, "/api/synthesize", `{"model":"mock","text":"  "}`)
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
