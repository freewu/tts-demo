// Command tts-manager-desktop 是 TTS Manager 的原生桌面壳。
//
// UI 用 NSGo（github.com/oneo-me/nsgo，Go 版 Native UI）写，业务逻辑仍复用现有
// Rust 后端 tts-server：启动时先尝试连本地 8848 端口，连不上就自己拉起
// target/{debug,release}/tts-server，退出时把它（和它的 python worker）一起收掉。
//
// 只允许一个实例；Windows 上常驻托盘（点 × 收进托盘，托盘「退出」才真退）。
package main

import (
	"github.com/oneo-me/nsgo"
)

func main() {
	// 后端是本进程拉起来的，就由本进程负责关掉。
	defer stopServer()

	// 只跑一个实例：已经有窗口在跑，就把它叫到前面，然后自己立刻退出。
	// （注意要在 nsgo.Run 之前，别先画出第二个窗口再关。）
	release, first := claimInstance(func() { appShell.Show() })
	if !first {
		return
	}
	defer release()

	nsgo.Run(Root)
}
