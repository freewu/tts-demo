//go:build windows

package main

import (
	"strings"
	"syscall"
	"unsafe"
)

// 系统文件选择框：comdlg32 的 GetOpenFileNameW。
//
// nsgo 只暴露了 PickImages（挑图片），参考音频得自己拉系统对话框 —— 让用户
// 手打路径太难受了。这里调的是最老的 Win32 API，好处是零依赖、系统原生、
// 记忆上次目录，缺点是需要自己摆 OPENFILENAMEW 结构体（字段顺序必须和
// windows.h 一致，一个都不能少）。
var (
	// user32 这个句柄 tray_windows.go 已经建好了，这里只加自己的那一个
	comdlg32             = syscall.NewLazyDLL("comdlg32.dll")
	procGetOpenFileNameW = comdlg32.NewProc("GetOpenFileNameW")
	procGetForeground    = user32.NewProc("GetForegroundWindow")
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
)

// audioFilter 是对话框里能选的类型。换行分隔，`|` 前是给人看的名字。
//
// 真能不能解码不在这里定：python 那边有 soundfile → wave → ffmpeg 三级兜底，
// 挡太严反而会挡住用户手里的罕见格式。
var audioFilter = strings.Join([]string{
	"音频文件", "*.wav;*.mp3;*.m4a;*.flac;*.ogg;*.oga;*.opus;*.aac;*.wma;*.aiff;*.aif;*.amr",
	"WAV", "*.wav",
	"压缩音频", "*.mp3;*.m4a;*.aac;*.opus;*.wma;*.amr",
	"所有文件", "*.*",
}, "\x00") + "\x00\x00"

// pickAudioFile 弹系统文件选择框，返回选中的路径；取消时返回空串。
//
// 必须跑在锁住的 OS 线程上吗？不用：GetOpenFileNameW 自己会发消息循环，
// 从任意线程都能弹（只不过不是模态于我们窗口）。owner 用当前前台窗口，
// 这样对话框至少会跟着主窗口跑。
func pickAudioFileImpl(title string) (string, error) {
	if title == "" {
		title = "选择参考音频"
	}
	buf := make([]uint16, 4096)
	filter, err := syscall.UTF16PtrFromString(audioFilter)
	if err != nil {
		return "", err
	}
	titlePtr, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return "", err
	}
	owner, _, _ := procGetForeground.Call()

	ofn := openFileNameW{
		Filter:      filter,
		FilterIndex: 1,
		File:        &buf[0],
		MaxFile:     uint32(len(buf)),
		Title:       titlePtr,
		Flags:       ofnPathMustExist | ofnFileMustExist | ofnExplorer | ofnNoChangeDir | ofnHideReadOnly,
	}
	// lStructSize 必须是「我们填到哪一版」的字节数：Vista 之后的结构体以
	// FlagsEx 结尾（x64 上是 144 字节），传这个值老系统也认。
	ofn.StructSize = uint32(unsafe.Offsetof(ofn.FlagsEx)) + 4
	ofn.Owner = owner

	ret, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if ret == 0 {
		// 用户取消和真出错都会返回 0；CommDlgExtendedError 全是 0 就没法区分，
		// 一半人按 Esc 一半人点取消，统一当成「没选」最省事。
		return "", nil
	}
	path := syscall.UTF16ToString(buf)
	return strings.TrimSpace(path), nil
}
