package main

import (
	"testing"

	"github.com/oneo-me/nsgo/nsgotest"
)

// TestMain 让 `nsgo test -target` 能在真实平台上跑同一批用例。
func TestMain(m *testing.M) { nsgotest.Main(m) }

// TestShellRenders 验证四个页面都能构建出来、导航可以切换。
// 后端故意指向一个关掉的端口，UI 应该降级而不是崩。
func TestShellRenders(t *testing.T) {
	t.Setenv("TTS_API", "http://127.0.0.1:1")
	t.Setenv("TTS_NO_SPAWN", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.Find("text:TTS Manager")
	app.Find("id:brand-logo") // 图标来自 logo.png（scripts/make_icon.py 生成）
	app.Find("text:多模型语音合成台")

	app.Press("text:试听与参数")
	app.Find("text:选模型、挑音色、写一段话，然后播放")

	app.Press("text:解释器与 venv")
	app.Find("text:下载并安装")

	app.Press("text:进度与错误")
	app.Find("text:最新的在最上面")

	app.Press("text:准备 · 激活 · 切换")
	app.Find("text:准备权重、激活 worker，随时换一个模型说话")
}

// TestSynthRequiresText 点合成时没有文本要给出提示，而不是发请求。
func TestSynthRequiresText(t *testing.T) {
	t.Setenv("TTS_API", "http://127.0.0.1:1")
	t.Setenv("TTS_NO_SPAWN", "1")

	app := nsgotest.Start(t, Root, nsgotest.Size(1180, 820))
	app.Press("text:试听与参数")
	app.Press("id:synth-run")
	app.Find("text:先输入要合成的文本")
}
