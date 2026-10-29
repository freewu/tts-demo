package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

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

	app.Press(fmt.Sprintf("id:logs-copy-%d-0", fixtureLogTs))
	app.Settle()
	if got := app.Clipboard; strings.Contains(got, "\n") || !strings.Contains(got, "准备完成") {
		t.Fatalf("单条复制应该是单独一行：%q", got)
	}
}
