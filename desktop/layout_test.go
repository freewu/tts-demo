package main

import (
	"strings"
	"testing"
	"time"

	"github.com/oneo-me/nsgo/core"
	"github.com/oneo-me/nsgo/nsgotest"
)

// startApp 起一个连着假后端的窗口。
func startApp(t *testing.T) *nsgotest.App {
	t.Helper()
	f := newFixture(t)
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")
	return nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
}

// TestPagesScroll 每个页面的内容都比窗口高，必须能滚到底——
// 之前滚动容器拿到的高度没有上界（FlexShrink 拿到的是内容高度），
// 容器被内容撑开，超出的部分根本看不到，也滚不动。
func TestPagesScroll(t *testing.T) {
	app := startApp(t)
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	for _, nav := range []string{"nav-synth", "nav-models", "nav-history", "nav-python", "nav-logs", "nav-settings"} {
		app.Press("id:" + nav)
		app.Settle()

		scroll := app.Find("id:page-scroll")
		// 关键：容器自身高度必须是「窗口剩下的那点」，不能被内容撑开
		if scroll.Frame.Size.Height >= 821 {
			t.Fatalf("%s 页的滚动容器被内容撑到 %v 高", nav, scroll.Frame.Size.Height)
		}
		space := scroll.Content.Height - scroll.Frame.Size.Height
		if space <= 0 {
			continue // 这页内容正好放得下
		}
		app.Scroll("id:page-scroll", space+50)
		app.Settle()
		if got := app.Find("id:page-scroll").Offset.Y; got <= 0 {
			t.Fatalf("%s 页滚不动：滚了 %v 还是停在顶部", nav, space)
		}
	}
}

// TestToastBottomRight 错误提示浮在右下角，不再占页面布局，而且能手动关掉。
func TestToastBottomRight(t *testing.T) {
	app := startApp(t)
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	// 什么都不填就点合成 → 本地校验失败 → 右下角弹一条
	app.Press("id:nav-synth")
	app.Settle()
	app.Press("id:synth-run")
	toast := app.WaitFor("id:toast", 3*time.Second)
	if toast.Frame.Origin.X < 600 || toast.Frame.Origin.Y < 400 {
		t.Fatalf("Toast 应该在右下角，实际在 %+v", toast.Frame)
	}
	// 关闭按钮贴在消息的右上角（都是 toast 的子节点，坐标可以直接比）
	closeBtn := app.Find("id:toast-close-corner")
	if gap := closeBtn.Frame.Origin.Y; gap > 8 {
		t.Fatalf("关闭按钮应该贴着消息的顶边，现在离顶 %v", gap)
	}
	if gap := toast.Frame.Size.Width - (closeBtn.Frame.Origin.X + closeBtn.Frame.Size.Width); gap > 8 {
		t.Fatalf("关闭按钮应该贴着消息的右边，现在离右 %v", gap)
	}
	// 正文给它让了位置，不能被压在按钮下面
	body := toast.Children[0]
	if len(body.Children) == 0 {
		t.Fatal("消息里没有正文")
	}
	line := body.Children[0]
	end := body.Frame.Origin.X + line.Frame.Origin.X + line.Frame.Size.Width
	if end > closeBtn.Frame.Origin.X {
		t.Fatalf("正文压到了关闭按钮上：正文到 %v，按钮从 %v 开始", end, closeBtn.Frame.Origin.X)
	}

	app.Press("id:toast-close")
	app.Settle()
	if app.Query("id:toast") != nil {
		t.Fatal("点了关闭，Toast 应该消失")
	}
}

// TestSynthPickerExpands 合成页的模型下拉是就地展开的：点得开、看得全、选完收起。
func TestSynthPickerExpands(t *testing.T) {
	app := startApp(t)
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)

	app.Press("id:nav-synth")
	app.Settle()
	if app.Query("id:pick-edge-tts") != nil {
		t.Fatal("没点开之前不该有选项")
	}
	app.Press("id:synth-model")
	app.Settle()
	app.Find("id:pick-edge-tts")
	app.Press("id:pick-edge-tts")
	app.Settle()
	if app.Query("id:pick-edge-tts") != nil {
		t.Fatal("选完应该自动收起")
	}
}

// TestModelTagsVisible 模型的 tags（尤其 non-commercial 这类许可证标签）要在卡片上露出来，
// 不然用户下完 1.5 GiB 才发现不能商用。
func TestModelTagsVisible(t *testing.T) {
	app := startApp(t)
	app.WaitFor("text:BreezeTTS 2", 5*time.Second)
	// 模型卡默认收起，只有前三行；tags / 体积在详情里
	expandCard(t, app, "your-tts")
	app.Find("text:non-commercial")
	app.Find("text:zero-shot")
	if app.Query("text:约 1.5 GiB（coqui 官方 release zip）") == nil {
		app.Find("text:体积参考：约 1.5 GiB（coqui 官方 release zip）")
	}
}

// TestNavSettingsBelowLogs 设置页排在日志页下面（用户习惯：先看日志，再改设置）。
func TestNavSettingsBelowLogs(t *testing.T) {
	app := startApp(t)
	app.WaitFor("id:nav-settings", 5*time.Second)
	logs := app.Find("id:nav-logs")
	settings := app.Find("id:nav-settings")
	if settings.Frame.Origin.Y <= logs.Frame.Origin.Y {
		t.Fatalf("设置应该在日志下面：logs.Y=%v settings.Y=%v", logs.Frame.Origin.Y, settings.Frame.Origin.Y)
	}
}

// TestLogsSelectable 日志正文要能像网页那样拖选复制。
// nsgo 里文字默认只在「选区」（View.Selectable）内可选，光有 Text 是拖不动的；
// 而每行右边「复制」按钮的字必须留在选区外，不然全选会拾一堆「复制」进去。
func TestLogsSelectable(t *testing.T) {
	app := startApp(t)
	app.WaitFor("id:nav-logs", 5*time.Second)
	app.Press("id:nav-logs")
	app.Settle()
	app.WaitFor("text:准备完成", 5*time.Second)

	if area := app.Find("id:logs-select"); !area.Props.SelectionArea {
		t.Fatal("日志这块要包一层 Selectable 的 View，否则拖选不了")
	}

	labels := app.Query("复制")
	if len(labels) == 0 {
		t.Fatal("应该有每行的「复制」按钮")
	}
	for _, label := range labels {
		if label.Props.Selectable != core.SelectableOff {
			t.Fatal("「复制」按钮的文字不该被拖选进去")
		}
	}
	// 行正文在选区里、用默认的 Auto，选中后高亮用主题的 Selection 色
	if got := app.Find("text:准备完成"); got.Props.Selectable == core.SelectableOff {
		t.Fatal("日志正文不能是不可选的")
	}
}

// TestLogsCopy 日志页能复制：整段（时间正序）和单条。
func TestLogsCopy(t *testing.T) {
	app := startApp(t)
	app.WaitFor("id:nav-logs", 5*time.Second)
	app.Press("id:nav-logs")
	app.Settle()
	// 日志是轮询来的：等它进来，「复制全部」才会从禁用变成可点
	app.WaitFor("text:准备完成", 5*time.Second)

	app.Press("id:logs-copy-all")
	app.Settle()
	if got := app.Clipboard; !strings.Contains(got, "准备完成") {
		t.Fatalf("复制全部的内容不对：%q", got)
	}
	if !strings.Contains(app.Clipboard, "  info   ") {
		t.Fatalf("复制的日志应该带级别列：%q", app.Clipboard)
	}

	app.Press("id:logs-copy-" + logLineKey(uint64(fixtureLogTs), "info", "core", "准备完成"))
	app.Settle()
	if got := app.Clipboard; strings.Contains(got, "\n") || !strings.Contains(got, "准备完成") {
		t.Fatalf("单条复制应该是单独一行：%q", got)
	}
}

// TestWideModelTextFitsWindow 长文案不能把模型卡撑出窗口。
//
// nsgo 的样式照 React Native 的默认值：FlexShrink 是 0，也就是「只长不缩」。
// 行里放一段长文本时容器会按 max-content 撑开而不折行——external 模型的
// blocked_reason（一大段官方命令）就足以把整列撑到比窗口还宽，右边「详情 /
// 启用」被挤出屏幕。用户看到的「模型项宽度不跟随窗体」就是这个。
func TestWideModelTextFitsWindow(t *testing.T) {
	long := strings.Repeat("这是一段很长的中文说明，用来看看会不会把卡片撑宽。", 12)
	f := newFixture(t)
	f.setExtraModels([]map[string]any{{
		"id": "indextts-2", "name": "IndexTTS 2", "engine": "external",
		"description": long,
		"languages":   []string{"zh", "en"}, "sample_rate": 22050,
		"voices":  []any{},
		"runtime": map[string]any{"state": "idle", "updated_at": 0, "voices": []string{}},
		"active":  false, "installed": false, "weights_cached": false, "usable": false,
		"blocked_reason": "IndexTTS 2 没有内置引擎：这个模型需要用官方代码单独跑，本应用不能下载/启用。\n" +
			"  git clone https://github.com/index-tts/index-tts && cd index-tts\n" +
			"  python -c \"from indextts.infer_v2 import IndexTTS2; t=IndexTTS2(cfg_path='checkpoints/config.yaml', " +
			"model_dir='checkpoints'); t.infer(spk_audio_prompt='ref.wav', text='要念的字', output_path='out.wav')\"",
		"weights": map[string]any{"state": "missing", "downloaded_bytes": 0, "total_bytes": 0},
	}})
	t.Setenv("TTS_API", f.server.URL)
	t.Setenv("TTS_NO_SPAWN", "1")
	t.Setenv("TTS_NO_PLAY", "1")
	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.WaitFor("id:nav-models", 5*time.Second)
	app.Press("id:nav-models")
	app.WaitFor("id:toggle-indextts-2", 5*time.Second)
	app.Settle()

	for _, size := range [][2]core.Points{{1180, 820}, {1600, 900}, {900, 700}} {
		app.Resize(size[0], size[1])
		app.Settle()

		scroll := app.Find("id:page-scroll").Frame.Size
		// 侧边栏 232 + 两端各 20 的页面留白
		if want := size[0] - 232 - 40; scroll.Width != want {
			t.Fatalf("窗口 %v 宽时滚动区是 %v，应该是 %v（被内容撑宽了）", size[0], scroll.Width, want)
		}
		// 标题区右边要留出「官网 + 详情 + 动作」三个按钮的位置，否则它们会被挤出窗口
		head := app.Find("id:toggle-indextts-2").Frame.Size.Width
		home := app.Find("id:homepage-indextts-2").Frame.Size.Width
		btn := app.Find("id:download-indextts-2").Frame.Size.Width
		// 卡片左右各 16 的内边距 + 标题和按钮行之间 10 的间距 + 行内两处 8 的间距
		if need := head + 32 + 10 + home + 8 + 44 + 8 + btn; need > scroll.Width-4 {
			t.Fatalf("窗口 %v 宽时模型卡要 %v 才放得下标题和三个按钮，滚动区只有 %v", size[0], need, scroll.Width)
		}
		// 长描述要折行（收起时最多两行），而不是一行横着铺出去
		desc := app.Query("text:" + long)
		if len(desc) != 1 {
			t.Fatalf("应该恰好一段描述，找到 %d 段", len(desc))
		}
		if h := desc[0].Frame.Size.Height; h < 25 {
			t.Fatalf("窗口 %v 宽时描述只有 %v 高，没有折行", size[0], h)
		}
	}
}
