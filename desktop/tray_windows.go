//go:build windows

package main

import (
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// 托盘（Shell_NotifyIcon）与「点 × 收进托盘」都在这个文件里。
//
// NSGo 没有托盘 API，所以直接跟 user32/shell32 打交道：
//   - 另起一个 OS 线程，建一个永不显示的窗口 + 自己的消息循环，
//     托盘图标的回调消息只有这个循环会取（NSGo 的循环只管它自己的窗口）；
//   - 主窗口是 NSGo 建的，用 EnumWindows 按进程号找出来，
//     再把它的窗口过程换成自己的：点 × 拦成「藏起来」，托盘「退出」才真退。
//
// 只有 windows 有实现；其它平台见 tray_other.go。

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassEx   = user32.NewProc("RegisterClassExW")
	procCreateWindowEx    = user32.NewProc("CreateWindowExW")
	procDefWindowProc     = user32.NewProc("DefWindowProcW")
	procGetMessage        = user32.NewProc("GetMessageW")
	procTranslateMessage  = user32.NewProc("TranslateMessage")
	procDispatchMessage   = user32.NewProc("DispatchMessageW")
	procPostQuitMessage   = user32.NewProc("PostQuitMessage")
	procRegisterWindowMsg = user32.NewProc("RegisterWindowMessageW")
	procGetModuleHandle   = kernel32.NewProc("GetModuleHandleW")
	procGetCurrentPid     = kernel32.NewProc("GetCurrentProcessId")
	procLoadIcon          = user32.NewProc("LoadIconW")
	procLoadImage         = user32.NewProc("LoadImageW")
	procGetSystemMetrics  = user32.NewProc("GetSystemMetrics")
	procCreatePopupMenu   = user32.NewProc("CreatePopupMenu")
	procAppendMenu        = user32.NewProc("AppendMenuW")
	procTrackPopupMenu    = user32.NewProc("TrackPopupMenu")
	procDestroyMenu       = user32.NewProc("DestroyMenu")
	procGetCursorPos      = user32.NewProc("GetCursorPos")
	procSetForeground     = user32.NewProc("SetForegroundWindow")
	procPostMessage       = user32.NewProc("PostMessageW")
	procShellNotifyIcon   = shell32.NewProc("Shell_NotifyIconW")

	procEnumWindows  = user32.NewProc("EnumWindows")
	procGetWindowPid = user32.NewProc("GetWindowThreadProcessId")
	procGetWindow    = user32.NewProc("GetWindow")
	procIsVisible    = user32.NewProc("IsWindowVisible")
	procShowWindow   = user32.NewProc("ShowWindow")
	procSetWndProc   = user32.NewProc("SetWindowLongPtrW")
	procCallWndProc  = user32.NewProc("CallWindowProcW")
	procDestroyWin   = user32.NewProc("DestroyWindow")
)

const (
	wmNull       = 0x0000
	wmDestroy    = 0x0002
	wmClose      = 0x0010
	wmLButtonUp  = 0x0202
	wmLButtonDbl = 0x0203
	wmRButtonUp  = 0x0205
	wmApp        = 0x8000

	trayCallbackMsg = wmApp + 1 // 托盘把鼠标事件发到这里

	nimAdd    = 0
	nimDelete = 2

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString    = 0x00000000
	mfSeparator = 0x00000800
	tpmRightBtn = 0x0002
	tpmReturnID = 0x0100

	imageIcon      = 1
	idiApplication = 32512
	gwOwner        = 4
	swHide         = 0
	smCXSmIcon     = 49
	smCYSmIcon     = 50
	gwlpWndProc    = ^uintptr(3) // GWLP_WNDPROC = -4（GWL_STYLE 才是 -16）

	menuShow = 1001
	menuHide = 1002
	menuQuit = 1003
)

type point struct {
	X, Y int32
}

type msgStruct struct {
	HWnd    syscall.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
	Private uint32
}

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   syscall.Handle
	Icon       syscall.Handle
	Cursor     syscall.Handle
	Background syscall.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     syscall.Handle
}

// notifyIconData 是 NOTIFYICONDATAW 的 v2 布局（不含 GUID，Vista 起都认）。
type notifyIconData struct {
	Size            uint32
	HWnd            syscall.Handle
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	Icon            syscall.Handle
	Tip             [128]uint16
	State           uint32
	StateMask       uint32
	Info            [256]uint16
	Version         uint32
	InfoTitle       [64]uint16
	InfoFlags       uint32
}

type trayState struct {
	actions   trayActions
	hwnd      syscall.Handle
	menu      syscall.Handle
	icon      syscall.Handle
	data      notifyIconData
	taskbar   uintptr // "TaskbarCreated"：Explorer 重启后要重新挂图标
	procReady chan struct{}
}

var (
	tray           trayState
	trayReady      atomic.Bool    // 图标真挂上了才拦窗口关闭
	mainHandle     atomic.Uintptr // NSGo 主窗口的 HWND，找到后缓存
	mainOldWndProc uintptr
)

// startTray 开始挂托盘：建窗口、加图标、跑消息循环。
func startTray(actions trayActions) {
	tray = trayState{actions: actions, procReady: make(chan struct{})}
	go func() {
		// 消息循环属于这个线程：CreateWindow 之后必须一直是同一个线程。
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		runTray()
	}()
}

func runTray() {
	hInst, _, _ := procGetModuleHandle.Call(0)
	className, _ := syscall.UTF16PtrFromString("TTSManagerTrayWnd")
	wc := wndClassEx{
		Size:      uint32(unsafe.Sizeof(wndClassEx{})),
		WndProc:   trayWindowProc,
		Instance:  syscall.Handle(hInst),
		ClassName: className,
	}
	if r, _, _ := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return
	}
	// 一扇永不显示的普通窗口（不是 message-only）：这样 Explorer 重启时
	// 广播的 TaskbarCreated 才收得到。
	hwnd, _, _ := procCreateWindowEx.Call(
		0, uintptr(unsafe.Pointer(className)), 0, 0, 0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return
	}
	tray.hwnd = syscall.Handle(hwnd)
	tray.taskbar, _, _ = procRegisterWindowMsg.Call(uintptr(unsafe.Pointer(
		mustUTF16("TaskbarCreated"),
	)))
	tray.menu = createTrayMenu()
	tray.icon = loadAppIcon(hInst)
	if !addTrayIcon() {
		return
	}
	trayReady.Store(true)
	close(tray.procReady)

	var m msgStruct
	for {
		r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 { // 0 = WM_QUIT，-1 = 出错
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func createTrayMenu() syscall.Handle {
	menu, _, _ := procCreatePopupMenu.Call()
	appendMenu(menu, mfString, menuShow, "显示主窗口")
	appendMenu(menu, mfString, menuHide, "收进托盘")
	appendMenu(menu, mfSeparator, 0, "")
	appendMenu(menu, mfString, menuQuit, "退出")
	return syscall.Handle(menu)
}

func appendMenu(menu uintptr, flags uintptr, id uintptr, label string) {
	text, _ := syscall.UTF16PtrFromString(label)
	procAppendMenu.Call(menu, flags, id, uintptr(unsafe.Pointer(text)))
}

// loadAppIcon 优先用 exe 里内嵌的图标（nsgo build 写进去的组 1），
// 拿不到再退回系统默认图标 —— 托盘绝不能是空白。
func loadAppIcon(hInst uintptr) syscall.Handle {
	cx, _, _ := procGetSystemMetrics.Call(smCXSmIcon)
	cy, _, _ := procGetSystemMetrics.Call(smCYSmIcon)
	if icon, _, _ := procLoadImage.Call(hInst, 1, imageIcon, cx, cy, 0); icon != 0 {
		return syscall.Handle(icon)
	}
	icon, _, _ := procLoadIcon.Call(0, idiApplication)
	return syscall.Handle(icon)
}

func addTrayIcon() bool {
	data := notifyIconData{
		HWnd:            tray.hwnd,
		ID:              1,
		Flags:           nifMessage | nifIcon | nifTip,
		CallbackMessage: trayCallbackMsg,
		Icon:            tray.icon,
	}
	data.Size = uint32(unsafe.Sizeof(data))
	copy(data.Tip[:], syscall.StringToUTF16("TTS Manager"))
	tray.data = data
	r, _, _ := procShellNotifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&tray.data)))
	return r != 0
}

// stopTray 退出前把图标摘掉，不然托盘上会留个点不动的幽灵图标。
func stopTray() {
	if tray.hwnd == 0 {
		return
	}
	procShellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&tray.data)))
	procDestroyWin.Call(uintptr(tray.hwnd))
}

var trayWindowProc = syscall.NewCallback(func(hwnd, msg, wparam, lparam uintptr) uintptr {
	switch msg {
	case trayCallbackMsg:
		switch uint32(lparam) & 0xffff {
		case wmLButtonUp, wmLButtonDbl:
			tray.actions.Show()
		case wmRButtonUp:
			showTrayMenu(hwnd)
		}
		return 0
	case wmClose:
		return 0 // 托盘窗口不接受关闭
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	if tray.taskbar != 0 && msg == tray.taskbar {
		// Explorer 重启了：图标没了，重新加一次
		addTrayIcon()
		return 0
	}
	r, _, _ := procDefWindowProc.Call(hwnd, msg, wparam, lparam)
	return r
})

func showTrayMenu(hwnd uintptr) {
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// 不先 SetForegroundWindow，点菜单外面时菜单不会自己消失。
	procSetForeground.Call(hwnd)
	id, _, _ := procTrackPopupMenu.Call(
		uintptr(tray.menu), tpmReturnID|tpmRightBtn,
		uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0,
	)
	procPostMessage.Call(hwnd, wmNull, 0, 0)
	switch id {
	case menuShow:
		tray.actions.Show()
	case menuHide:
		tray.actions.Hide()
	case menuQuit:
		tray.actions.Quit()
	}
}

// watchMainWindow 等 NSGo 的主窗口出来，然后接管它的关闭按钮。
func watchMainWindow() {
	go func() {
		select {
		case <-tray.procReady:
		case <-time.After(5 * time.Second):
			// 托盘都没起来（注册窗口类失败等），还是把关闭拦下来
		}
		if !trayReady.Load() {
			return // 托盘没挂上：照旧让 × 直接退出，别把窗口藏进一个不存在的托盘
		}
		for i := 0; i < 100; i++ {
			if hwnd := findMainWindow(); hwnd != 0 {
				// 先存旧过程再换：换完之后马上会来消息。
				mainOldWndProc, _, _ = procSetWndProc.Call(uintptr(hwnd), gwlpWndProc, mainWindowProc)
				if mainOldWndProc != 0 {
					mainHandle.Store(uintptr(hwnd))
				}
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}()
}

// mainWindowProc 只拦一件事：用户点 × 时收进托盘，而不是结束进程。
var mainWindowProc = syscall.NewCallback(func(hwnd, msg, wparam, lparam uintptr) uintptr {
	if msg == wmClose && !quitRequested.Load() {
		hideWindow()
		return 0
	}
	r, _, _ := procCallWndProc.Call(mainOldWndProc, hwnd, msg, wparam, lparam)
	return r
})

func hideWindow() {
	hwnd := mainHandle.Load()
	if hwnd == 0 {
		hwnd = uintptr(findMainWindow())
	}
	if hwnd != 0 {
		procShowWindow.Call(hwnd, swHide)
	}
}

// findMainWindow 找出本进程里那个可见、无 owner 的顶层窗口（就是 NSGo 的主窗口）。
//
// 枚举的回调只能拿到两个整数参数，所以「传参」只能走包级变量。
func findMainWindow() syscall.Handle {
	pid, _, _ := procGetCurrentPid.Call()
	enumPid = uint32(pid)
	enumFound = 0
	procEnumWindows.Call(enumWindowsProc, 0)
	return syscall.Handle(enumFound)
}

var (
	enumPid   uint32
	enumFound uintptr
)

var enumWindowsProc = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
	var pid uint32
	procGetWindowPid.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid != enumPid {
		return 1
	}
	if visible, _, _ := procIsVisible.Call(hwnd); visible == 0 {
		return 1
	}
	if owner, _, _ := procGetWindow.Call(hwnd, gwOwner); owner != 0 {
		return 1
	}
	enumFound = hwnd
	return 0 // 只要第一个，停止枚举
})

func mustUTF16(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return nil
	}
	return p
}
