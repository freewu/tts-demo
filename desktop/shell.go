package main

import (
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oneo-me/nsgo/core"
	"github.com/oneo-me/nsgo/desktop"
)

// trayActions 是托盘菜单要做的三件事。
type trayActions struct {
	Show func()
	Hide func()
	Quit func()
}

// shell 把「窗口做点事」的请求从别的 goroutine 送回 UI 线程。
//
// 托盘回调来自 win32 消息循环、第二个实例的请求来自网络 goroutine，
// 而 NSGo 的 Scope 只能在 UI 线程上用，所以一律走 cx.Post。
type shell struct {
	once sync.Once
	mu   sync.Mutex
	cx   *core.Scope
}

var appShell = &shell{}

// quitRequested 表示这次关窗是真的要退出。没置位时点窗口的 × 只是收进托盘。
var quitRequested atomic.Bool

// bind 记下 Scope，并在第一次绑定时挂上托盘图标。
func (s *shell) bind(cx *core.Scope) {
	s.mu.Lock()
	s.cx = cx
	s.mu.Unlock()
	s.once.Do(func() {
		if testing.Testing() {
			return // 无头 UI 测试不挂托盘：否则每跑一个用例就在托盘区留一个图标
		}
		startTray(trayActions{Show: s.Show, Hide: s.Hide, Quit: s.Quit})
		watchMainWindow()
	})
}

func (s *shell) scope() *core.Scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cx
}

// Show 把窗口叫到前台并且取消隐藏（托盘单击 / 双击、又启动了一次应用）。
func (s *shell) Show() {
	cx := s.scope()
	if cx == nil {
		return // 界面还没起来，等会儿它自己会显示
	}
	cx.Post(func() { desktop.OrderFront(cx) })
}

// Hide 只把窗口收起来，后端与 worker 继续跑。
func (s *shell) Hide() { hideWindow() }

// Quit 真的退出：先置位，再走一次关窗，否则会被当成「收进托盘」。
func (s *shell) Quit() {
	quitRequested.Store(true)
	stopTray()
	cx := s.scope()
	if cx == nil {
		os.Exit(0)
	}
	cx.Post(func() { desktop.CloseWindow(cx) })
	// 兜底：托盘图标已经摘了，万一关窗没生效，窗口就再也叫不回来了。
	// 5 秒后自己收摊（先把后端收掉，别留孤儿进程）。
	time.AfterFunc(5*time.Second, func() {
		stopServer()
		os.Exit(0)
	})
}
