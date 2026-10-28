// Command tts-manager-desktop 是 TTS Manager 的原生桌面壳。
//
// UI 用 NSGo（github.com/oneo-me/nsgo，Go 版 Native UI）写，业务逻辑仍复用现有
// Rust 后端 tts-server：启动时先尝试连本地 8848 端口，连不上就自己拉起
// target/{debug,release}/tts-server，退出时把它（和它的 python worker）一起收掉。
package main

import (
	"github.com/oneo-me/nsgo"
)

func main() {
	// 后端是本进程拉起来的，就由本进程负责关掉。
	defer stopServer()

	nsgo.Run(Root)
}
