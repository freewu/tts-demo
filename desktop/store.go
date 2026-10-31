package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/oneo-me/nsgo/core"
)

// logLine 是日志列表的一行；key 让 Each 能复用行。
type logLine struct {
	key     string
	at      time.Time
	level   string
	source  string
	message string
}

// store 是 UI 的全部数据。只在引擎 goroutine 上读写：
// 其它 goroutine 通过 ui.post / core.Scope.Post 回到引擎再改。
type store struct {
	models    []ModelInfo
	env       EnvStatus
	groups    []EnvGroup
	py        *PythonReport
	versions  []string
	logs      []logLine
	settings  *SettingsResponse
	history   []HistoryEntry
	result    *SynthResult
	connected bool
	status    string
	connErr   string
	busy      string
	busySince uint64
	// jobElapsed 是后端报的「这个合成任务跑了多久」。
	// 界面事件驱动、不会自己重绘，所以轮询时把它 post 回来当心跳：
	// 用户能看见时间在走，不至于以为卡死了。
	jobElapsed uint64
	notice     string
	err        string
	// clones 是克隆音色的参考音频库（<root>/voices）。
	clones  []VoiceFile
	cloneAt string
	// playing 是正在试听的参考音频绝对路径（空 = 没在放）。
	playing string
	// recStarted 是本次录音的开始时间（毫秒时间戳，0 = 没在录）；
	// recElapsed 是「已录了多久」，跟 jobElapsed 一样靠 post 当心跳才不会冻住。
	recStarted uint64
	recElapsed uint64
	// refTexts 记每条参考音频各自填过的参考文本：切来切去不会把 A 的文本
	// 带到 B 上（文本配错了，克隆出来的就不是 B 那个人的声音了）。
	refTexts map[string]string
	// expanded 记哪些模型卡展开了详情：默认全部收起，只露前三行。
	expanded map[string]bool
	// toastAt 是最近一条提示的时间：右下角的弹窗到点自己消失。
	toastAt uint64
}

// say 弹一条成功/信息类提示。
func (s *store) say(msg string) {
	s.notice, s.err, s.toastAt = msg, "", nowMilli()
}

// fail 弹一条错误提示。
func (s *store) fail(msg string) {
	s.err, s.notice, s.toastAt = msg, "", nowMilli()
}

// clearToast 收起当前的提示。
func (s *store) clearToast() {
	s.err, s.notice, s.toastAt = "", "", 0
}

// ui 把信号、数据和动作绑在一起。
type ui struct {
	cx    *core.Scope
	ctx   context.Context
	cl    *client
	st    *store
	rev   *core.Signal[int]
	page  *core.Signal[string]
	model *core.Signal[string]
	draft *core.Signal[string]
	voice *core.Signal[string]
	speed *core.Signal[float32]
	// 设置页里正在编辑的两个目录（空 = 用默认）
	modelsDir *core.Signal[string]
	outDir    *core.Signal[string]
	ver       *core.Signal[string]
	// pickOpen 是合成页模型下拉的就地展开状态。
	pickOpen *core.Signal[bool]
	// filter 是「模型」页当前的筛选维度（模型多了以后比逐张卡片翻快）。
	filter *core.Signal[string]
	// refAudio 是当前选中的克隆参考音频（VoiceFile.ID，空 = 用内置音色）。
	refAudio *core.Signal[string]
	// refText 是参考音频对应的文字稿（Breeze / Qwen3-TTS 克隆要用）。
	refText *core.Signal[string]
	// clonePath 是「导入本机文件」输入框里的路径。
	clonePath *core.Signal[string]
	// picking 表示系统文件选择框正开着（防止连点弹出两个对话框）。
	picking *core.Signal[bool]

	refreshing atomic.Bool
}

func newUI(cx *core.Scope) *ui {
	u := &ui{
		cx:    cx,
		ctx:   cx.Context(),
		cl:    newClient(apiBase()),
		st:    &store{status: "正在启动…", refTexts: map[string]string{}},
		rev:   core.NewSignal(cx, 0),
		page:  core.NewSignal(cx, "models"),
		model: core.NewSignal(cx, ""),
		draft: core.NewSignal(cx, ""),
		voice: core.NewSignal(cx, ""),
		speed: core.NewSignal(cx, float32(1)),

		modelsDir: core.NewSignal(cx, ""),
		outDir:    core.NewSignal(cx, ""),
		ver:       core.NewSignal(cx, ""),
		pickOpen:  core.NewSignal(cx, false),
		filter:    core.NewSignal(cx, filterAll),
		refAudio:  core.NewSignal(cx, ""),
		refText:   core.NewSignal(cx, ""),
		clonePath: core.NewSignal(cx, ""),
		picking:   core.NewSignal(cx, false),
	}
	cx.Cleanup(stopServer)
	return u
}

// data 读取时可让当前绑定跟着 rev 一起更新。
func (u *ui) data() *store {
	u.rev.Get()
	return u.st
}

// bump 触发所有绑定重新求值。
func (u *ui) bump() { u.rev.Set(u.rev.Get() + 1) }

// post 把一次数据修改送回引擎 goroutine。
func (u *ui) post(fn func()) {
	u.cx.Post(func() {
		if u.ctx.Err() != nil {
			return
		}
		fn()
		u.bump()
	})
}

// nowMilli 是当前的毫秒时间戳（进度条算「已经跑了多久」）。
func nowMilli() uint64 { return uint64(time.Now().UnixMilli()) }

// ---------------------------------------------------------------- 拉取数据

func (u *ui) refresh() {
	if !u.refreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer u.refreshing.Store(false)
		ctx, cancel := context.WithTimeout(u.ctx, 25*time.Second)
		defer cancel()
		var res struct {
			Models []ModelInfo `json:"models"`
			Env    EnvStatus   `json:"env"`
			Active *string     `json:"active"`
		}
		err := u.cl.do(ctx, http.MethodGet, "/api/models", nil, &res, 20*time.Second)
		var logs struct {
			Events []Event `json:"events"`
		}
		_ = u.cl.do(ctx, http.MethodGet, "/api/logs?limit=400", nil, &logs, 10*time.Second)
		var settings SettingsResponse
		settingsErr := u.cl.do(ctx, http.MethodGet, "/api/settings", nil, &settings, 10*time.Second)
		var history struct {
			Items []HistoryEntry `json:"items"`
		}
		_ = u.cl.do(ctx, http.MethodGet, "/api/history?limit=100", nil, &history, 10*time.Second)
		var clips VoicesResponse
		_ = u.cl.do(ctx, http.MethodGet, "/api/voices", nil, &clips, 10*time.Second)
		u.post(func() {
			if err != nil {
				u.st.connected = false
				u.st.status = "后端未连接"
				u.st.connErr = err.Error()
				return
			}
			u.st.connected = true
			u.st.status = "后端已就绪"
			u.st.connErr = ""
			u.st.models = res.Models
			u.st.env = res.Env
			u.applyLogs(logs.Events)
			if settingsErr == nil {
				u.applySettings(settings)
			}
			u.st.history = history.Items
			u.st.clones = clips.Voices
			u.st.cloneAt = clips.Dir
			u.pickModel(res.Active)
		})
	}()
}

// pickModel 在没选模型时挑一个「能用的」：已启用 > 第一个权重就绪的 > 第一个。
// 权重没下完的模型选中了也只能换来一次失败，所以不优先选它。
//
// 换模型一律走 selectModel：音色要跟着落到新模型的第一个。
func (u *ui) pickModel(active *string) {
	if u.model.Get() != "" {
		if m, ok := u.modelByID(u.model.Get()); !ok || m.Weights.Ready() {
			// 模型不动，但音色可能还没就位（刚启动、worker 刚报上新音色）
			u.clampVoice()
			return
		}
		// 之前选的模型权重没了（被删/换版本），落到能用的那个
	}
	if active != nil {
		if m, ok := u.modelByID(*active); ok && m.Weights.Ready() && m.Active {
			u.selectModel(*active)
			return
		}
	}
	for _, m := range u.st.models {
		if m.Featured && m.Weights.Ready() {
			u.selectModel(m.ID)
			return
		}
	}
	for _, m := range u.st.models {
		if m.Weights.Ready() {
			u.selectModel(m.ID)
			return
		}
	}
	if len(u.st.models) > 0 {
		u.selectModel(u.st.models[0].ID)
	}
}

// modelByID 按 id 找模型。
func (u *ui) modelByID(id string) (ModelInfo, bool) {
	for _, m := range u.st.models {
		if m.ID == id {
			return m, true
		}
	}
	return ModelInfo{}, false
}

// logLineKey 给一行日志一个稳定的 key：时间戳 + 内容。
//
// 不能用下标：新日志插到最上面会把所有下标顶掉，Each 就会把每一行都当新行重建，
// 用户拖选中的文字（选区认的是节点 id）下一帧就没了。内容 + 时间戳相同的两行
// 视觉上一模一样，挤在同一个 key 上无所谓。
func logLineKey(ts uint64, level, source, message string) string {
	return fmt.Sprintf("%d|%s|%s|%s", ts, level, source, message)
}

func (u *ui) applyLogs(events []Event) {
	lines := make([]logLine, 0, len(events))
	seen := make(map[string]int, len(events))
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Type != "log" && ev.Type != "progress" && ev.Type != "status" && ev.Type != "env" {
			continue
		}
		level := ev.Level
		message := ev.Message
		source := ev.Source
		switch ev.Type {
		case "progress":
			level = "progress"
			source = ev.Stage
		case "status":
			level = "status"
			source = ev.Model
			message = ev.State
			if ev.Message != "" {
				message += " · " + ev.Message
			}
		case "env":
			level = "env"
			source = "python"
			message = ev.State + " · " + ev.Message
		}
		if level == "" {
			level = "info"
		}
		key := logLineKey(ev.Ts, level, source, message)
		// 完全一样的行（同毫秒同内容）加个序号，免得 Each 拿到重复 key
		seen[key]++
		if n := seen[key]; n > 1 {
			key = fmt.Sprintf("%s#%d", key, n)
		}
		lines = append(lines, logLine{
			key:     key,
			at:      time.UnixMilli(int64(ev.Ts)),
			level:   level,
			source:  source,
			message: message,
		})
	}
	u.st.logs = lines
}

// refreshPython 拉取解释器清单。
func (u *ui) refreshPython(refresh bool) {
	path := "/api/python"
	if refresh {
		path += "?refresh=true"
	}
	go func() {
		ctx, cancel := context.WithTimeout(u.ctx, 60*time.Second)
		defer cancel()
		var res struct {
			Report PythonReport `json:"report"`
			Env    EnvStatus    `json:"env"`
			Groups []EnvGroup   `json:"groups"`
		}
		err := u.cl.do(ctx, http.MethodGet, path, nil, &res, 55*time.Second)
		u.post(func() {
			if err != nil {
				u.st.fail(err.Error())
				return
			}
			report := res.Report
			u.st.py = &report
			u.st.env = res.Env
			u.st.groups = res.Groups
		})
	}()
}

// fetchVersions 查询可下载的 CPython 版本。
func (u *ui) fetchVersions() {
	u.post(func() {
		u.st.say("正在查询可下载版本…")
	})
	go func() {
		ctx, cancel := context.WithTimeout(u.ctx, 60*time.Second)
		defer cancel()
		var res struct {
			OK       bool     `json:"ok"`
			Versions []string `json:"versions"`
			Error    string   `json:"error"`
		}
		err := u.cl.do(ctx, http.MethodGet, "/api/python/versions", nil, &res, 55*time.Second)
		u.post(func() {
			switch {
			case err != nil:
				u.st.fail(err.Error())
			case !res.OK:
				u.st.fail(res.Error)
			default:
				u.st.versions = res.Versions
				u.st.say(fmt.Sprintf("共 %d 个版本可下载", len(res.Versions)))
			}
		})
	}()
}

// ---------------------------------------------------------------- 动作

// action 跑一个会改服务端状态的请求，期间把按钮置灰。
func (u *ui) action(busy string, fn func(ctx context.Context) (string, error)) {
	u.post(func() {
		u.st.busy = busy
		u.st.busySince = nowMilli()
		u.st.clearToast()
	})
	go func() {
		ctx, cancel := context.WithTimeout(u.ctx, 30*time.Minute)
		defer cancel()
		msg, err := fn(ctx)
		u.post(func() {
			u.st.busy = ""
			u.st.busySince = 0
			u.st.jobElapsed = 0
			if err != nil {
				u.st.fail(err.Error())
				return
			}
			if msg != "" {
				u.st.say(msg)
			}
		})
		u.refresh()
	}()
}

// ---------------------------------------------------------------- 克隆音色

// pickClone 弹系统文件选择框挑一段参考音频，选完直接导入。
//
// 对话框是阻塞的（GetOpenFileNameW 自己带货消息循环），所以扔到后台 goroutine：
// 界面照常重绘，选完再 post 回来。选中的不是 wav 也没关系 —— 交给后端转码。
func (u *ui) pickClone() {
	if u.picking.Get() {
		return
	}
	u.picking.Set(true)
	go func() {
		path, err := pickAudioFile("选择参考音频（wav / mp3 / m4a / flac…）")
		u.post(func() {
			u.picking.Set(false)
			if err != nil {
				u.st.fail(err.Error())
				return
			}
			if path == "" { // 点了取消
				return
			}
			u.clonePath.Set(path)
			u.importPath(path)
		})
	}()
}

// importClone 把输入框里填的本机路径导入参考音频库。
func (u *ui) importClone() {
	path := cleanAudioPath(u.clonePath.Get())
	if path == "" {
		u.post(func() {
			u.st.fail("先选一个音频文件，或者把完整路径填进输入框（例如 D:/ref.wav）")
		})
		return
	}
	u.importPath(path)
}

// importPath 把本机的一个音频文件交给后端入库。
//
// 不是 wav 的（mp3 / m4a / flac…）后端会先转成 wav 再存，转换期间的进度
// 打进「日志」页和状态栏；这里只留一条「正在导入」的忙碌提示。
func (u *ui) importPath(path string) { u.importPathWith(path, false) }

// importPathWith 导入后可选把源文件删掉（录音落到临时目录时用）。
func (u *ui) importPathWith(path string, removeAfter bool) {
	u.action("正在导入参考音频…（不是 wav 会先转码）", func(ctx context.Context) (string, error) {
		var out VoiceFile
		body := map[string]any{"path": path}
		err := u.cl.do(ctx, http.MethodPost, "/api/voices", body, &out, 3*time.Minute)
		if removeAfter {
			_ = os.Remove(path) // 录的临时 wav，入库后就没用了
		}
		if err != nil {
			return "", err
		}
		u.post(func() {
			u.clonePath.Set("")
			// 同一段音频重复导入会命中同一个 id，参考文本就当作重新填
			delete(u.st.refTexts, out.ID)
			u.pickRef(out.ID)
			u.st.say("已导入参考音频：" + out.Name)
		})
		// 顺序以服务端为准：本地把自己插到最前面的话，下一次刷新列表会跳位，
		// 看起来就像「刚导入的取样被换成了另一条」。
		u.refreshVoices()
		return "", nil
	})
}

// refreshVoices 重新拉一次参考音频库（服务端按入库时间倒序）。
func (u *ui) refreshVoices() {
	go func() {
		var clips VoicesResponse
		if err := u.cl.do(u.ctx, http.MethodGet, "/api/voices", nil, &clips, 10*time.Second); err != nil {
			return
		}
		u.post(func() { u.st.clones, u.st.cloneAt = clips.Voices, clips.Dir })
	}()
}

// pickRef 切换当前使用的参考音频，参考文本按取样各记各的。
func (u *ui) pickRef(id string) {
	cur := u.refAudio.Get()
	if cur != "" && cur != id {
		u.st.refTexts[cur] = u.refText.Get()
	}
	u.refAudio.Set(id)
	if id == "" || id == cur {
		if id == "" {
			u.refText.Set("")
		}
		return
	}
	u.refText.Set(u.st.refTexts[id])
}

// ---------------------------------------------------------------- 试听 / 录音

// playVoice 试听一条参考音频；再点同一条就是停止。
func (u *ui) playVoice(id string) {
	dir := u.data().cloneAt
	if dir == "" {
		u.post(func() { u.st.fail("还没拿到参考音频目录，连上后端再试") })
		return
	}
	path := filepath.Join(dir, id)
	if currentVoiceClip() == path {
		u.stopVoice()
		return
	}
	if err := playVoiceClip(path); err != nil {
		u.post(func() { u.st.fail("试听失败：" + err.Error()) })
		return
	}
	u.post(func() {
		u.st.playing = path
		u.st.say("试听：" + u.cloneName(id))
	})
	// 播完（或被下一次播放顶掉）再把按钮恢复成「▶」
	go func() {
		for i := 0; i < 3000; i++ { // 最多盯 10 分钟
			time.Sleep(200 * time.Millisecond)
			if currentVoiceClip() != path {
				break
			}
		}
		u.post(func() {
			if u.st.playing == path {
				u.st.playing = ""
			}
		})
	}()
}

// stopVoice 停掉正在试听的音频。
func (u *ui) stopVoice() {
	stopVoiceClip()
	u.post(func() { u.st.playing = "" })
}

// recordToggle 开始 / 停止录音；停下来直接入库并选中。
func (u *ui) recordToggle() {
	if isRecording() {
		u.stopRecord()
		return
	}
	u.stopVoice() // 别把扬声器里的声音录进去
	if err := startRecording(); err != nil {
		u.post(func() { u.st.fail(err.Error()) })
		return
	}
	started := nowMilli()
	u.post(func() {
		u.st.recStarted = started
		u.st.recElapsed = 0
		u.st.say("正在录音：对着话筒说 3~10 秒，说完再点一次「停止录音」")
	})
	// 录制时长是界面上的唯一反馈，得靠定时 post 才涨得动
	go func() {
		for {
			time.Sleep(400 * time.Millisecond)
			if !isRecording() {
				return
			}
			u.post(func() { u.st.recElapsed = nowMilli() - u.st.recStarted })
		}
	}()
}

// stopRecord 停止录音 → 落成临时 wav → 交给后端入库（顺带删掉临时文件）。
func (u *ui) stopRecord() {
	tmp, err := os.CreateTemp("", "tts-rec-*.wav")
	if err != nil {
		cancelRecording()
		u.post(func() {
			u.st.recStarted, u.st.recElapsed = 0, 0
			u.st.fail("录音存不成临时文件：" + err.Error())
		})
		return
	}
	path := tmp.Name()
	tmp.Close() // MCI 自己会写这个文件，先把句柄放掉
	if err := stopRecording(path); err != nil {
		_ = os.Remove(path)
		u.post(func() {
			u.st.recStarted, u.st.recElapsed = 0, 0
			u.st.fail(err.Error())
		})
		return
	}
	u.post(func() {
		u.st.recStarted, u.st.recElapsed = 0, 0
	})
	u.importPathWith(path, true)
}

// pickAudioFile 是系统文件选择框（实现见 picker_windows.go / picker_other.go）。
// 测试里会换成假的，免得真弹出对话框。
var pickAudioFile = pickAudioFileImpl

// cleanAudioPath 收拾粘贴进来的路径：资源管理器「复制文件地址」会带引号。
func cleanAudioPath(path string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(path), `"`))
}

// deleteClone 删掉当前选中的参考音频。
func (u *ui) deleteClone(id string) {
	u.action("正在删除参考音频…", func(ctx context.Context) (string, error) {
		path := "/api/voices/" + url.PathEscape(id)
		if err := u.cl.do(ctx, http.MethodDelete, path, nil, nil, 30*time.Second); err != nil {
			return "", err
		}
		u.post(func() {
			list := make([]VoiceFile, 0, len(u.st.clones))
			for _, v := range u.st.clones {
				if v.ID != id {
					list = append(list, v)
				}
			}
			u.st.clones = list
			delete(u.st.refTexts, id)
			if u.refAudio.Get() == id {
				u.pickRef("")
			}
			u.st.say("已删除参考音频")
		})
		return "", nil
	})
}

// cloneName 把参考音频 id 翻成展示名（找不到就原样返回）。
func (u *ui) cloneName(id string) string {
	for _, v := range u.data().clones {
		if v.ID == id {
			name := v.Name
			if v.DurationMS > 0 {
				name += fmt.Sprintf("（%.1fs）", float64(v.DurationMS)/1000)
			}
			return name
		}
	}
	return id
}

// ---------------------------------------------------------------- 设置

// applySettings 把服务端返回的目录同步到界面（编辑框只在首次加载时填）。
func (u *ui) applySettings(res SettingsResponse) {
	first := u.st.settings == nil
	u.st.settings = &res
	if !first {
		return
	}
	if res.Layout.ModelsDir != nil {
		u.modelsDir.Set(*res.Layout.ModelsDir)
	}
	if res.Layout.OutDir != nil {
		u.outDir.Set(*res.Layout.OutDir)
	}
}

// refreshSettings 只重拉目录设置（保存后立刻能看到生效路径）。
func (u *ui) refreshSettings() {
	go func() {
		ctx, cancel := context.WithTimeout(u.ctx, 15*time.Second)
		defer cancel()
		var res SettingsResponse
		err := u.cl.do(ctx, http.MethodGet, "/api/settings", nil, &res, 12*time.Second)
		u.post(func() {
			if err != nil {
				u.st.fail(err.Error())
				return
			}
			u.st.settings = &res
		})
	}()
}

func (u *ui) saveSettings() {
	modelsDir, outDir := u.modelsDir.Get(), u.outDir.Get()
	u.action("保存设置", func(ctx context.Context) (string, error) {
		body := map[string]any{"models_dir": modelsDir, "out_dir": outDir}
		var res SettingsResponse
		if err := u.cl.do(ctx, http.MethodPut, "/api/settings", body, &res, 20*time.Second); err != nil {
			return "", err
		}
		u.post(func() { u.st.settings = &res })
		return "目录已更新：" + res.DirPair.ModelsDir + " · " + res.DirPair.OutDir, nil
	})
}

func (u *ui) resetSettings() {
	u.action("恢复默认目录", func(ctx context.Context) (string, error) {
		// 空字符串 = 恢复默认目录（null 在服务端表示「别动」）
		body := map[string]string{"models_dir": "", "out_dir": ""}
		var res SettingsResponse
		if err := u.cl.do(ctx, http.MethodPut, "/api/settings", body, &res, 20*time.Second); err != nil {
			return "", err
		}
		u.post(func() {
			u.st.settings = &res
			u.modelsDir.Set("")
			u.outDir.Set("")
		})
		return "已恢复默认目录", nil
	})
}

// ---------------------------------------------------------------- 生成记录

func (u *ui) refreshHistory() {
	go func() {
		ctx, cancel := context.WithTimeout(u.ctx, 15*time.Second)
		defer cancel()
		var res struct {
			Items []HistoryEntry `json:"items"`
		}
		err := u.cl.do(ctx, http.MethodGet, "/api/history?limit=100", nil, &res, 12*time.Second)
		u.post(func() {
			if err != nil {
				u.st.fail(err.Error())
				return
			}
			u.st.history = res.Items
		})
	}()
}

func (u *ui) deleteHistory(file string) {
	u.action("删除 "+file, func(ctx context.Context) (string, error) {
		err := u.cl.do(ctx, http.MethodDelete, "/api/history/"+url.PathEscape(file), nil, nil, 20*time.Second)
		u.refreshHistory()
		return "已删除 " + file, err
	})
}

// playEntry 播放一条历史记录。
func (u *ui) playEntry(entry HistoryEntry) {
	path := entry.Path
	go func() {
		err := playAudio(path)
		u.post(func() {
			if err != nil {
				u.st.fail("播放失败: " + err.Error())
				return
			}
			u.st.say("正在播放 " + entry.File)
		})
	}()
}

// modelOpen 报告某个模型卡是不是展开着（默认收起）。
func (u *ui) modelOpen(id string) bool { return u.data().expanded[id] }

// ---------------------------------------------------------------- 模型筛选

// 模型列表的筛选维度。
const (
	filterAll     = "all"
	filterActive  = "active"
	filterReady   = "ready"
	filterMissing = "missing"
	filterBlocked = "blocked"
	filterClone   = "clone"
)

// filterLabel 是筛选维度的中文名（筛选生效时写在数量前面）。
func filterLabel(id string) string {
	switch id {
	case filterActive:
		return "已启用"
	case filterReady:
		return "权重就绪"
	case filterMissing:
		return "还没下完"
	case filterBlocked:
		return "本机不可用"
	case filterClone:
		return "可克隆"
	default:
		return "全部"
	}
}

// matchFilter 判断一个模型是否属于这个筛选维度。
func matchFilter(m ModelInfo, id string) bool {
	switch id {
	case filterActive:
		return m.Active
	case filterReady:
		return m.Weights.Ready()
	case filterMissing:
		return !m.Weights.Ready()
	case filterBlocked:
		return m.BlockedReason != ""
	case filterClone:
		return m.Clone
	default:
		return true
	}
}

// filterModels 返回当前筛选下要展示的模型。
func filterModels(all []ModelInfo, id string) []ModelInfo {
	if id == filterAll {
		return all
	}
	out := make([]ModelInfo, 0, len(all))
	for _, m := range all {
		if matchFilter(m, id) {
			out = append(out, m)
		}
	}
	return out
}

// modelFilter 是当前筛选维度。
func (u *ui) modelFilter() string { return u.filter.Get() }

// toggleModel 展开/收起模型卡详情。
func (u *ui) toggleModel(id string) {
	u.post(func() {
		if u.st.expanded == nil {
			u.st.expanded = map[string]bool{}
		}
		u.st.expanded[id] = !u.st.expanded[id]
	})
}

func (u *ui) prepareModel(id string) {
	u.action("准备 "+id, func(ctx context.Context) (string, error) {
		err := u.cl.do(ctx, http.MethodPost, "/api/models/"+id+"/prepare", nil, nil, 60*time.Second)
		return "已开始准备 " + id + "，进度见「日志」", err
	})
}

func (u *ui) activateModel(id string) {
	u.action("激活 "+id, func(ctx context.Context) (string, error) {
		err := u.cl.do(ctx, http.MethodPost, "/api/models/"+id+"/activate", nil, nil, 30*time.Minute)
		if err != nil {
			return "", err
		}
		return id + " 已激活", nil
	})
}

func (u *ui) deactivateModel(id string) {
	u.action("停用 "+id, func(ctx context.Context) (string, error) {
		err := u.cl.do(ctx, http.MethodPost, "/api/models/"+id+"/deactivate", nil, nil, 60*time.Second)
		return "已停用 " + id, err
	})
}

func (u *ui) synthesize() {
	id, text, voice, speed := u.model.Get(), u.draft.Get(), u.voice.Get(), u.speed.Get()
	refAudio, refText := u.refAudio.Get(), strings.TrimSpace(u.refText.Get())
	if text == "" {
		u.post(func() { u.st.fail("先输入要合成的文本") })
		return
	}
	// 权重没下完就别发请求了，直接告诉用户去哪儿点
	if m, ok := u.modelByID(id); ok && !m.Weights.Ready() {
		u.post(func() {
			u.st.fail(m.Name + " 还没就绪（权重没下完），先去「模型」页点「下载」")
		})
		return
	}
	u.action("合成中…", func(ctx context.Context) (string, error) {
		body := map[string]any{"model": id, "text": text, "speed": speed}
		if refAudio != "" {
			// 选了克隆音色：参考音频优先，内置音色就不传了
			body["ref_audio"] = refAudio
			if refText != "" {
				body["ref_text"] = refText
			}
		} else if voice != "" {
			body["voice"] = voice
		}
		// 只排队：立刻拿到任务 id（参数错留在这里就能报，不用等推理完）
		var queued struct {
			Job SynthJob `json:"job"`
		}
		if err := u.cl.do(ctx, http.MethodPost, "/api/synthesize", body, &queued, 30*time.Second); err != nil {
			return "", err
		}
		if queued.Job.ID == "" {
			return "", fmt.Errorf("后端没有返回任务 id（版本不匹配？重启 tts-server 再试）")
		}
		// 然后轮询到出结果：模型跑几分钟到十几分钟都行。
		// 先查一次再等，不然「已经跑完了」也要白等一个间隔。
		for {
			var cur struct {
				Job SynthJob `json:"job"`
			}
			if err := u.cl.do(ctx, http.MethodGet, "/api/synthesize/"+url.PathEscape(queued.Job.ID), nil, &cur, 30*time.Second); err != nil {
				return "", err
			}
			// 心跳：让「已等待 N 秒」真的在涨（界面只在 post 时重绘）
			u.post(func() { u.st.jobElapsed = cur.Job.ElapsedMS })
			switch cur.Job.State {
			case "done":
				if cur.Job.Result == nil {
					return "", fmt.Errorf("任务 %s 完成了但没有结果，去「生成记录」里看看", queued.Job.ID)
				}
				res := *cur.Job.Result
				u.post(func() { u.st.result = &res })
				return fmt.Sprintf("合成完成：%.2fs", float64(res.DurationMS)/1000), nil
			case "failed":
				msg := strings.TrimSpace(cur.Job.Error)
				if msg == "" {
					msg = "合成失败（后端没给原因，看看日志页）"
				}
				return "", errors.New(msg)
			}
			select {
			case <-ctx.Done():
				return "", fmt.Errorf("等了太久还没合成完（任务 %s 仍在后台跑，完成后会出现在记录里）", queued.Job.ID)
			case <-time.After(500 * time.Millisecond):
			}
		}
	})
}

func (u *ui) play() {
	res := u.st.result
	if res == nil {
		return
	}
	path := res.AudioPath
	go func() {
		err := playAudio(path)
		u.post(func() {
			if err != nil {
				u.st.fail("播放失败: " + err.Error())
			} else {
				u.st.say("正在播放 " + path)
			}
		})
	}()
}

func (u *ui) selectPython(path string) {
	u.action("切换解释器", func(ctx context.Context) (string, error) {
		body := map[string]any{"path": path}
		err := u.cl.do(ctx, http.MethodPost, "/api/python/select", body, nil, 30*time.Second)
		if err != nil {
			return "", err
		}
		return "已切换基础解释器，记得重建 venv", nil
	})
	u.refreshPython(true)
}

func (u *ui) installPython(version string) {
	if version == "" {
		u.post(func() { u.st.fail("先填一个版本号，例如 3.12") })
		return
	}
	u.action("下载 python "+version, func(ctx context.Context) (string, error) {
		body := map[string]any{"version": version}
		err := u.cl.do(ctx, http.MethodPost, "/api/python/install", body, nil, 30*time.Second)
		if err != nil {
			return "", err
		}
		return "开始下载 python " + version + "，进度见「日志」", nil
	})
}

func (u *ui) removePython(version string) {
	u.action("删除 python "+version, func(ctx context.Context) (string, error) {
		body := map[string]any{"version": version}
		err := u.cl.do(ctx, http.MethodPost, "/api/python/remove", body, nil, 60*time.Second)
		if err != nil {
			return "", err
		}
		return "已删除 python " + version, nil
	})
	u.refreshPython(true)
}

func (u *ui) recreateVenv() {
	u.action("重建 venv", func(ctx context.Context) (string, error) {
		err := u.cl.do(ctx, http.MethodPost, "/api/python/recreate", map[string]any{}, nil, 60*time.Second)
		if err != nil {
			return "", err
		}
		return "开始重建 venv（会重装依赖），进度见「日志」", nil
	})
}

// activateGroup 切换激活的 python 环境组（空 = 共享环境）。
//
// 切完之后共享环境里的模型会集体变成「不可用」，所以这里刷一遍模型列表。
func (u *ui) activateGroup(group string) {
	label := "共享环境"
	for _, g := range u.st.groups {
		if g.Name == group {
			label = g.Label
		}
	}
	u.action("切到"+label, func(ctx context.Context) (string, error) {
		payload := map[string]any{"venv": group}
		var res struct {
			Env    EnvStatus  `json:"env"`
			Groups []EnvGroup `json:"groups"`
		}
		if err := u.cl.do(ctx, http.MethodPost, "/api/env/activate", payload, &res, 120*time.Second); err != nil {
			return "", err
		}
		u.post(func() {
			u.st.env = res.Env
			u.st.groups = res.Groups
		})
		u.refreshPython(false)
		u.refresh()
		return "已切到" + label + "（其他组的模型暂时不可用）", nil
	})
}

// connect 确保后端可用：能连上就用现成的，否则自己拉起一个。
func (u *ui) connect() {
	go func() {
		if u.cl.ping(u.ctx) {
			u.post(func() {
				u.st.connected = true
				u.st.status = "后端已就绪"
			})
			u.refresh()
			u.refreshPython(false)
			return
		}
		if os.Getenv("TTS_NO_SPAWN") != "" {
			u.post(func() {
				u.st.connected = false
				u.st.status = "后端未运行"
				u.st.connErr = "已设置 TTS_NO_SPAWN，不自动拉起 tts-server"
			})
			return
		}
		u.post(func() { u.st.status = "正在启动后端…" })
		err := startServer(u.ctx, u.cl, func(msg string) {
			u.post(func() { u.st.status = msg })
		})
		if err != nil {
			u.post(func() {
				u.st.connected = false
				u.st.status = "后端未启动"
				u.st.connErr = err.Error()
			})
			return
		}
		u.post(func() {
			u.st.connected = true
			u.st.status = "后端已就绪"
			u.st.connErr = ""
		})
		u.refresh()
		u.refreshPython(false)
	}()
}

// poll 定时刷新，保证准备/激活的进度能自己走起来。
// poll 定期拉一次后端状态。有人正在下载权重时加快到 0.7s，
// 进度条才不会一格一格的跳；闲下来回到 2s，别白白打接口。
func (u *ui) poll() {
	go func() {
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-u.ctx.Done():
				return
			case <-timer.C:
				u.refresh()
				interval := 2 * time.Second
				for _, m := range u.data().models {
					if m.Weights.State == "downloading" {
						interval = 700 * time.Millisecond
						break
					}
				}
				timer.Reset(interval)
			}
		}
	}()
}
