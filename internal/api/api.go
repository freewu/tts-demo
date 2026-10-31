// Package api 是 HTTP API + 静态站点。
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tts "github.com/bluefrog/tts-manager"
	"github.com/bluefrog/tts-manager/internal/core"
	"github.com/bluefrog/tts-manager/internal/events"
	"github.com/bluefrog/tts-manager/internal/history"
	"github.com/bluefrog/tts-manager/internal/paths"
	"github.com/bluefrog/tts-manager/internal/pyenv"
	"github.com/bluefrog/tts-manager/internal/voices"
)

// Server 是 API 处理器集合。
type Server struct {
	Core *core.Core
}

// New 建处理器。
func New(c *core.Core) *Server { return &Server{Core: c} }

// Handler 返回带静态文件回退的 http.Handler。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /api/info", s.info)
	mux.HandleFunc("GET /api/models", s.listModels)
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("PUT /api/settings", s.putSettings)
	mux.HandleFunc("GET /api/history", s.listHistory)
	mux.HandleFunc("DELETE /api/history/{file}", s.deleteHistory)
	mux.HandleFunc("GET /api/models/{id}", s.getModel)
	mux.HandleFunc("POST /api/models/{id}/prepare", s.prepareModel)
	mux.HandleFunc("POST /api/models/{id}/activate", s.activateModel)
	mux.HandleFunc("POST /api/models/{id}/deactivate", s.deactivateModel)
	mux.HandleFunc("POST /api/deactivate-all", s.deactivateAll)
	mux.HandleFunc("POST /api/synthesize", s.synthesize)
	mux.HandleFunc("GET /api/synthesize", s.listSynthJobs)
	mux.HandleFunc("GET /api/synthesize/{id}", s.synthJob)
	mux.HandleFunc("GET /api/voices", s.listVoices)
	mux.HandleFunc("POST /api/voices", s.saveVoice)
	mux.HandleFunc("DELETE /api/voices/{id}", s.deleteVoice)
	mux.HandleFunc("GET /api/voices/{id}/audio", s.serveVoiceAudio)
	mux.HandleFunc("GET /api/env", s.envStatus)
	mux.HandleFunc("POST /api/env/setup", s.envSetup)
	mux.HandleFunc("POST /api/env/activate", s.envActivate)
	mux.HandleFunc("GET /api/python", s.pythonReport)
	mux.HandleFunc("GET /api/python/versions", s.pythonVersions)
	mux.HandleFunc("POST /api/python/install", s.pythonInstall)
	mux.HandleFunc("POST /api/python/remove", s.pythonRemove)
	mux.HandleFunc("POST /api/python/select", s.pythonSelect)
	mux.HandleFunc("POST /api/python/recreate", s.pythonRecreate)
	mux.HandleFunc("GET /api/events", s.eventsSSE)
	mux.HandleFunc("GET /api/logs", s.logs)
	mux.HandleFunc("GET /api/hub/{repo...}", s.hubProbe)
	mux.HandleFunc("GET /audio/{file}", s.serveAudio)

	webDir := tts.ResolveWebDir(s.Core.Paths.RuntimeDir())
	if webDir == "" {
		log.Printf("未找到 web/dist，先返回内置占位页（可运行 `just web-build`）")
	}
	return withCORS(s.fallbackHandler(mux, webDir))
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,DELETE,OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// fallbackHandler 未命中 mux 时：静态文件 → SPA index.html → 占位页。
func (s *Server) fallbackHandler(mux *http.ServeMux, webDir string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := mux.Handler(r)
		if pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		if webDir != "" && r.Method == http.MethodGet {
			if s.serveStatic(w, r, webDir) {
				return
			}
		}
		s.fallbackPage(w, r)
	})
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request, webDir string) bool {
	clean := filepath.Clean("/" + strings.TrimPrefix(r.URL.Path, "/"))
	file := filepath.Join(webDir, filepath.FromSlash(clean))
	if info, err := os.Stat(file); err == nil && !info.IsDir() {
		if contentType := mime.TypeByExtension(filepath.Ext(file)); contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		http.ServeFile(w, r, file)
		return true
	}
	index := filepath.Join(webDir, "index.html")
	if _, err := os.Stat(index); err != nil {
		return false
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeFile(w, r, index)
	return true
}

// ---------------------------------------------------------------- 错误

type apiError struct {
	status  int
	message string
}

func badRequest(message string) *apiError { return &apiError{http.StatusBadRequest, message} }
func notFound(message string) *apiError   { return &apiError{http.StatusNotFound, message} }
func internal(message string) *apiError   { return &apiError{http.StatusInternalServerError, message} }

// fromError 把 core 的错误映射成 HTTP：模型没准备好是 409（状态冲突），
// 不认识的模型是 404，其余的才是 500。
func fromError(err error) *apiError {
	var notReady *core.NotReadyError
	if errors.As(err, &notReady) {
		return &apiError{http.StatusConflict, notReady.Message}
	}
	var unknown *core.UnknownModelError
	if errors.As(err, &unknown) {
		return &apiError{http.StatusNotFound, unknown.Error()}
	}
	// 参考音频库的「不存在 / 输入不合法」和 core 的参数校验，都是用户能自己改的
	if errors.Is(err, voices.ErrNotFound) {
		return &apiError{http.StatusNotFound, err.Error()}
	}
	if errors.Is(err, voices.ErrBadInput) || errors.Is(err, core.ErrInvalidInput) || errors.Is(err, core.ErrNoGroup) {
		return &apiError{http.StatusBadRequest, err.Error()}
	}
	if errors.Is(err, core.ErrJobNotFound) {
		return &apiError{http.StatusNotFound, err.Error()}
	}
	return internal(err.Error())
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		log.Printf("写响应失败: %v", err)
	}
}

func writeError(w http.ResponseWriter, err *apiError) {
	writeJSON(w, err.status, map[string]any{"error": err.message, "ok": false})
}

func writeErr(w http.ResponseWriter, err error) { writeError(w, fromError(err)) }

func decodeBody(r *http.Request, target any) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, target)
}

func queryBool(r *http.Request, key string) bool {
	switch strings.ToLower(r.URL.Query().Get(key)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// ---------------------------------------------------------------- 处理器

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "tts-server", "version": tts.Version})
}

func (s *Server) info(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.Core.Info())
}

func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	models := s.Core.Models(queryBool(r, "refresh"))
	env := s.Core.EnvStatus()
	writeJSON(w, http.StatusOK, map[string]any{
		"models": models,
		"env":    env,
		"gpu":    s.Core.GPU(queryBool(r, "refresh")),
		// 兼容旧调用方：第一个启用的模型
		"active": s.Core.ActiveModel(),
		// 全部启用的模型（合成页在这几个之间切换）
		"active_models": s.Core.ActiveModels(),
	})
}

// ---------------------------------------------------------------- 目录设置

func (s *Server) getSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.settingsPayload())
}

func (s *Server) settingsPayload() map[string]any {
	p := s.Core.Paths
	return map[string]any{
		"layout":     p.Layout(),
		"models_dir": p.ModelsDir(),
		"out_dir":    p.OutDir(),
		"defaults": map[string]string{
			"models_dir": p.DefaultModelsDir(),
			"out_dir":    p.DefaultOutDir(),
		},
		"root": p.Root,
	}
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ModelsDir *string `json:"models_dir"`
		OutDir    *string `json:"out_dir"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, badRequest("请求体不是合法 JSON: "+err.Error()))
		return
	}
	// 相对路径直接当参数错误（而不是等到 core 里报 500）
	for _, dir := range []*string{body.ModelsDir, body.OutDir} {
		if dir != nil && strings.TrimSpace(*dir) != "" && !filepath.IsAbs(*dir) {
			writeError(w, badRequest("目录必须写绝对路径："+*dir))
			return
		}
	}
	// nil（没传）保持原样，""（空串）恢复默认 —— 判断都在 core 里
	if _, err := s.Core.UpdateLayout(body.ModelsDir, body.OutDir); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.settingsPayload())
}

// ---------------------------------------------------------------- 生成记录

func (s *Server) listHistory(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 0 {
			limit = parsed
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":   s.Core.History(limit),
		"out_dir": s.Core.Paths.OutDir(),
	})
}

func (s *Server) deleteHistory(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	if file == "" || strings.ContainsAny(file, `/\`) || strings.Contains(file, "..") {
		writeError(w, badRequest("非法的文件名："+file))
		return
	}
	if err := s.Core.DeleteHistory(file); err != nil {
		if errors.Is(err, history.ErrInvalid) {
			writeError(w, badRequest(err.Error()))
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) getModel(w http.ResponseWriter, r *http.Request) {
	info, err := s.Core.Model(r.PathValue("id"))
	if err != nil {
		writeError(w, notFound(err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) prepareModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.Core.Spec(id); err != nil {
		writeError(w, notFound(err.Error()))
		return
	}
	modelID := id
	go func() {
		if err := s.Core.Prepare(modelID); err != nil {
			log.Printf("准备模型 %s 失败: %v", modelID, err)
		}
	}()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "preparing", "model": id})
}

func (s *Server) activateModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	runtime, err := s.Core.Activate(id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "model": id, "runtime": runtime})
}

func (s *Server) deactivateModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.Core.Deactivate(id); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "model": id})
}

func (s *Server) deactivateAll(w http.ResponseWriter, _ *http.Request) {
	s.Core.DisableAll()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// synthesize 只负责排队，立刻返回 202 + 任务 id。
//
// 长文本推理十几分钟很正常，同步挂在那里的话浏览器/反向代理/桌面壳的
// http.Client 谁先到超时谁就掐连接，用户看到「合成失败」，其实模型还在跑。
// 参数错误（空文本、未知模型、不能克隆却给了 ref_audio）还是在这里就 400/404，
// 不会「排队成功了然后后台才失败」。
func (s *Server) synthesize(w http.ResponseWriter, r *http.Request) {
	var req core.SynthRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, badRequest("请求体不是合法 JSON: "+err.Error()))
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeError(w, badRequest("文本不能为空"))
		return
	}
	job, err := s.Core.EnqueueSynth(req)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Location", "/api/synthesize/"+job.ID)
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job, "ok": true})
}

// synthJob 返回一个合成任务的状态；没结束就带 elapsed_ms 让前端自己算进度。
func (s *Server) synthJob(w http.ResponseWriter, r *http.Request) {
	job, err := s.Core.SynthJob(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": job, "ok": true})
}

// listSynthJobs 列出最近的合成任务（新 → 旧），桌面壳重启后也能看到还在跑的。
func (s *Server) listSynthJobs(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": s.Core.SynthJobs(limit), "ok": true})
}

// listVoices 列出克隆音色的参考音频。
func (s *Server) listVoices(w http.ResponseWriter, r *http.Request) {
	list, err := s.Core.ListVoices()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"voices": list,
		"dir":    s.Core.Paths.VoicesDir(),
	})
}

// saveVoice 收一条参考音频：web 走 multipart 上传，桌面壳直接给本机路径。
func (s *Server) saveVoice(w http.ResponseWriter, r *http.Request) {
	contentType := strings.ToLower(r.Header.Get("content-type"))
	if strings.HasPrefix(contentType, "application/json") {
		var req struct {
			Path string `json:"path"`
		}
		if err := decodeBody(r, &req); err != nil {
			writeError(w, badRequest("请求体不是合法 JSON: "+err.Error()))
			return
		}
		voice, err := s.Core.ImportVoice(req.Path)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, voice)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, voices.MaxBytes+(1<<20))
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, badRequest("没收到文件（表单字段名要叫 file）: "+err.Error()))
		return
	}
	defer file.Close()
	name := header.Filename
	voice, err := s.Core.SaveVoice(name, file)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, voice)
}

// serveVoiceAudio 把库里的参考音频发出去，供界面「试听」。
//
// 走 ServeFile 是因为它自带 Range 支持：浏览器的 <audio> 拖动进度条、
// 桌面壳的播放器都会先发一个小 Range 请求探路。
func (s *Server) serveVoiceAudio(w http.ResponseWriter, r *http.Request) {
	path, err := s.Core.VoicePath(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", audioMime(path))
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, path)
}

// deleteVoice 删掉一条参考音频。
func (s *Server) deleteVoice(w http.ResponseWriter, r *http.Request) {
	if err := s.Core.DeleteVoice(r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) envStatus(w http.ResponseWriter, r *http.Request) {
	describe := map[string]string{}
	for _, pair := range s.Core.Paths.Describe() {
		describe[pair[0]] = pair[1]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"env":    s.Core.EnvStatus(),
		"groups": s.Core.EnvGroups(),
		"paths":  describe,
		"uv":     pyenv.DetectUv(),
		"gpu":    s.Core.GPU(queryBool(r, "refresh")),
	})
}

func (s *Server) envSetup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model   *string `json:"model"`
		Prepare bool    `json:"prepare"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeError(w, badRequest("请求体不是合法 JSON: "+err.Error()))
		return
	}
	model := req.Model
	prepare := req.Prepare
	go func() {
		if err := s.Core.SetupEnv(model); err != nil {
			log.Printf("安装 python 环境失败: %v", err)
		}
		if prepare && model != nil {
			if err := s.Core.Prepare(*model); err != nil {
				log.Printf("准备模型 %s 失败: %v", *model, err)
			}
		}
	}()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "installing"})
}

// envActivate 切换激活的环境组（`{"venv": "indextts2"}`，空串 = 共享环境）。
func (s *Server) envActivate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Venv *string `json:"venv"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeError(w, badRequest("请求体不是合法 JSON: "+err.Error()))
		return
	}
	group := ""
	if req.Venv != nil {
		group = *req.Venv
	}
	if err := s.Core.SetActiveEnvGroup(group); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"env":    s.Core.EnvStatus(),
		"groups": s.Core.EnvGroups(),
	})
}

// ---------------------------------------------------------------- python 管理

func (s *Server) pythonReport(w http.ResponseWriter, r *http.Request) {
	report := s.Core.PythonReport(queryBool(r, "refresh"))
	writeJSON(w, http.StatusOK, map[string]any{
		"report": report,
		"env":    s.Core.EnvStatus(),
		"groups": s.Core.EnvGroups(),
	})
}

func (s *Server) pythonVersions(w http.ResponseWriter, _ *http.Request) {
	versions, err := s.Core.PythonAvailableVersions()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "versions": []string{}, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "versions": versions})
}

func (s *Server) pythonInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Version string `json:"version"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeError(w, badRequest("请求体不是合法 JSON: "+err.Error()))
		return
	}
	version := req.Version
	go func() {
		installed, err := s.Core.PythonInstall(version)
		if err != nil {
			s.Core.Events.Error("python", fmt.Sprintf("安装 python %s 失败: %v", version, err))
			return
		}
		s.Core.Events.Info("python", "python "+installed+" 安装完成")
	}()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true, "version": version})
}

func (s *Server) pythonRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Version string `json:"version"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeError(w, badRequest("请求体不是合法 JSON: "+err.Error()))
		return
	}
	if err := s.Core.PythonRemove(req.Version); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) pythonSelect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path *string `json:"path"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeError(w, badRequest("请求体不是合法 JSON: "+err.Error()))
		return
	}
	if err := s.Core.PythonSelect(req.Path); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "env": s.Core.EnvStatus()})
}

func (s *Server) pythonRecreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model *string `json:"model"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeError(w, badRequest("请求体不是合法 JSON: "+err.Error()))
		return
	}
	extras := []string{}
	if req.Model != nil {
		spec, err := s.Core.Spec(*req.Model)
		if err != nil {
			writeError(w, notFound(err.Error()))
			return
		}
		extras = append(extras, spec.Extras...)
	}
	go func() {
		if err := s.Core.PythonRecreate(extras); err != nil {
			s.Core.Events.Error("python", "重建虚拟环境失败: "+err.Error())
		}
	}()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true})
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = min(parsed, 1000)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": s.Core.Events.Recent(limit)})
}

func (s *Server) eventsSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, internal("当前连接不支持 SSE"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	stream, cancel := s.Core.Events.Subscribe()
	defer cancel()

	writeEvent := func(ev events.Event) bool {
		raw, err := json.Marshal(ev)
		if err != nil {
			return true
		}
		if _, err := fmt.Fprintf(w, "event: event\ndata: %s\n\n", raw); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	for _, ev := range s.Core.Events.Recent(50) {
		if !writeEvent(ev) {
			return
		}
	}

	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev, open := <-stream:
			if !open {
				return
			}
			if !writeEvent(ev) {
				return
			}
		}
	}
}

func (s *Server) hubProbe(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("repo")
	info := s.Core.HubInfo(repo, queryBool(r, "refresh"))
	writeJSON(w, http.StatusOK, map[string]any{"repo": repo, "info": info})
}

func (s *Server) serveAudio(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	if strings.ContainsAny(file, `/\`) || strings.Contains(file, "..") {
		writeError(w, badRequest("非法文件名"))
		return
	}
	path := filepath.Join(s.Core.Paths.OutDir(), file)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		writeError(w, notFound("音频不存在: "+file))
		return
	}
	w.Header().Set("Content-Type", audioMime(path))
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeFile(w, r, path)
}

func audioMime(path string) string {
	switch strings.ToLower(strings.TrimPrefix(filepath.Ext(path), ".")) {
	case "mp3":
		return "audio/mpeg"
	case "ogg":
		return "audio/ogg"
	case "flac":
		return "audio/flac"
	default:
		return "audio/wav"
	}
}

func (s *Server) fallbackPage(w http.ResponseWriter, _ *http.Request) {
	models := s.Core.Models(false)
	env := s.Core.EnvStatus()

	var rows strings.Builder
	for _, info := range models {
		state := info.Runtime.State
		if info.Active {
			state = "激活中"
		}
		fmt.Fprintf(&rows, "<tr><td>%s</td><td>%s</td><td>%s</td><td>%s</td></tr>",
			html.EscapeString(info.Name), html.EscapeString(info.Engine),
			html.EscapeString(info.Repo), html.EscapeString(state))
	}
	venv := "未创建"
	if env.VenvPython != nil {
		venv = *env.VenvPython
	}

	page := `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">
<title>TTS Manager</title>
<style>
body{font-family:ui-sans-serif,system-ui,"Segoe UI",sans-serif;background:#0b1020;color:#e6ebff;margin:0;padding:40px}
h1{font-size:22px;margin:0 0 8px} .hint{color:#8b97c6;font-size:13px;margin-bottom:24px}
table{border-collapse:collapse;width:100%;max-width:960px} td,th{padding:10px 12px;border-bottom:1px solid #1e2a52;text-align:left;font-size:14px}
th{color:#8b97c6;font-weight:500} code{background:#151c33;padding:2px 6px;border-radius:4px}
.box{background:#121a33;border:1px solid #1e2a52;border-radius:10px;padding:16px;max-width:960px}
</style></head><body>
<h1>TTS Manager API 已启动</h1>
<div class="hint">未检测到 React 前端构建产物（web/dist）。运行 <code>just web-build</code> 或 <code>just dev</code> 后用 Vite 端口访问。</div>
<div class="box"><table><tr><th>模型</th><th>引擎</th><th>仓库</th><th>状态</th></tr>` + rows.String() + `</table></div>
<div class="box" style="margin-top:16px">
<p>Python 环境：<code>` + html.EscapeString(env.Message) + `</code>（venv: <code>` + html.EscapeString(venv) + `</code>）</p>
<p>API 示例：<code>POST /api/models/breeze-tts-2/prepare</code> · <code>POST /api/synthesize</code>（异步，返回 202 + job id）· <code>GET /api/events</code></p>
</div></body></html>`

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, page)
}

// Serve 在指定地址上启动 API + 静态站点（阻塞）。
func Serve(c *core.Core, host string, port int) error {
	addr := fmt.Sprintf("%s:%d", host, port)
	log.Printf("API 就绪: http://%s", addr)
	server := &http.Server{
		Addr:              addr,
		Handler:           New(c).Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}
	return server.ListenAndServe()
}

// DescribePaths 是给 CLI 打印用的目录清单。
func DescribePaths(p *paths.Paths) [][2]string { return p.Describe() }
