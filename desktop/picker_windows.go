//go:build windows

package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// 系统文件选择框：comdlg32 的 GetOpenFileNameW。
//
// nsgo 只暴露了 PickImages（挑图片，还会顺手读文件/缩放），参考音频得自己拉
// 系统对话框 —— 让用户手打路径太难受了。这里调的是最老的 Win32 API，好处是
// 零依赖、系统原生、记忆上次目录，缺点是需要自己摆 OPENFILENAMEW 结构体
// （字段顺序必须和 windows.h 一致，一个都不能少）。
var (
	// user32 这个句柄 tray_windows.go 已经建好了，这里只加自己的那两个
	comdlg32                 = syscall.NewLazyDLL("comdlg32.dll")
	procGetOpenFileNameW     = comdlg32.NewProc("GetOpenFileNameW")
	procCommDlgExtendedError = comdlg32.NewProc("CommDlgExtendedError")
	ole32                    = syscall.NewLazyDLL("ole32.dll")
	procCoInitializeEx       = ole32.NewProc("CoInitializeEx")
	procCoUninitialize       = ole32.NewProc("CoUninitialize")
	procGetForegroundWindow  = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadPID   = user32.NewProc("GetWindowThreadProcessId")
)

// openFileNameW 对应 Win32 的 OPENFILENAMEW。
type openFileNameW struct {
	StructSize      uint32
	Owner           uintptr
	Instance        uintptr
	Filter          *uint16
	CustomFilter    *uint16
	MaxCustomFilter uint32
	FilterIndex     uint32
	File            *uint16
	MaxFile         uint32
	FileTitle       *uint16
	MaxFileTitle    uint32
	InitialDir      *uint16
	Title           *uint16
	Flags           uint32
	FileOffset      uint16
	FileExtension   uint16
	DefaultExt      *uint16
	CustomData      uintptr
	Hook            uintptr
	TemplateName    *uint16
	Reserved        unsafe.Pointer
	ReservedLen     uint32
	FlagsEx         uint32
}

const (
	ofnPathMustExist = 0x00000800
	ofnFileMustExist = 0x00001000
	ofnExplorer      = 0x00080000
	ofnNoChangeDir   = 0x00000008
	ofnHideReadOnly  = 0x00000004

	// COINIT_APARTMENTTHREADED：common dialog 内部是 IFileDialog（COM），
	// 调用线程得是 STA。
	coinitApartmentThreaded = 0x2
)

// audioFilter 是对话框里能选的类型。`\x00` 分隔，`|` 那套是给 Qt 用的，Win32
// 要的是「名字\0模式\0名字\0模式\0\0」。
//
// 真能不能解码不在这里定：python 那边有 soundfile → wave → ffmpeg 三级兜底，
// 挡太严反而会挡住用户手里的罕见格式。
var audioFilter = strings.Join([]string{
	"音频文件", "*.wav;*.mp3;*.m4a;*.flac;*.ogg;*.oga;*.opus;*.aac;*.wma;*.aiff;*.aif;*.amr",
	"WAV", "*.wav",
	"压缩音频", "*.mp3;*.m4a;*.aac;*.opus;*.wma;*.amr",
	"所有文件", "*.*",
}, "\x00") + "\x00\x00"

// utf16Filter 把过滤串转成 UTF-16 缓冲区（保留中间和结尾的 NUL）。
//
// 不能用 syscall.UTF16PtrFromString：它一遇到 NUL 就返回 EINVAL
// （"string contains NUL"），而过滤器**必须**用 NUL 分隔 —— 之前「点『选择
// 音频文件』没反应、系统框不弹」就是这个：拿不到指针直接返回错误，
// GetOpenFileNameW 根本没被调用。
func utf16Filter(filter string) []uint16 {
	return utf16.Encode([]rune(filter))
}

// pickAudioFileImpl 弹系统文件选择框，返回选中的路径；取消时返回空串。
func pickAudioFileImpl(title string) (string, error) {
	if title == "" {
		title = "选择参考音频"
	}
	filter := utf16Filter(audioFilter)
	titlePtr, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, 4096)

	// 对话框在自己的线程上跑自己的模态消息循环，所以：
	//   1. 锁一个 OS 线程，别让运行时把这段挪到别的线程去；
	//   2. 把这个线程初始化成 STA —— Vista 之后 common dialog 内部是
	//      IFileDialog（COM），文档要求调用线程先 CoInitializeEx；Win10/11
	//      上实测不初始化也能弹，但留着这步不亏。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded); int32(hr) >= 0 {
		defer procCoUninitialize.Call()
	}

	ofn := openFileNameW{
		Filter:      &filter[0],
		FilterIndex: 1,
		File:        &buf[0],
		MaxFile:     uint32(len(buf)),
		Title:       titlePtr,
		Flags:       ofnPathMustExist | ofnFileMustExist | ofnExplorer | ofnNoChangeDir | ofnHideReadOnly,
	}
	// lStructSize 必须是「我们填到哪一版」的字节数：Vista 之后的结构体以
	// FlagsEx 结尾（x64 上是 152 字节），传这个值老系统也认。
	ofn.StructSize = uint32(unsafe.Offsetof(ofn.FlagsEx)) + 4
	ofn.Owner = ownWindow()

	ret, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if ret == 0 {
		// 用户取消时扩展错误码是 0；非 0 是「真出错」，别再静默当成取消，
		// 否则界面上一片安静，谁也不知道为什么没弹。
		if code, _, _ := procCommDlgExtendedError.Call(); code != 0 {
			return "", fmt.Errorf("系统文件选择框打不开（CommDlgExtendedError=0x%04x）", code)
		}
		return "", nil
	}
	path := syscall.UTF16ToString(buf)
	return strings.TrimSpace(path), nil
}

// ownWindow 返回属于本进程的前台窗口；不是我们自己的就返回 0（无 owner）。
//
// 不直接拿 GetForegroundWindow 当 owner：用户可能已经切到别的程序上，那时
// 对话框会变成**别人窗口**的模态子窗口，行为很怪。我们的窗口不在前台时
// 干脆不要 owner —— 对话框照样能弹，只是不跟着主窗口跑。
func ownWindow() uintptr {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return 0
	}
	var pid uint32
	procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if int(pid) != os.Getpid() {
		return 0
	}
	return hwnd
}
