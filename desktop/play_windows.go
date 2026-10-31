//go:build windows

package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Windows 上走 MCI（winmm）：wav / mp3 / flac 都能放，异步播放，
// 不用外挂播放器进程 —— Media.SoundPlayer 只支持 wav，edge-tts 的 mp3 会静默失败。
var (
	winmm           = syscall.NewLazyDLL("winmm.dll")
	procMciSend     = winmm.NewProc("mciSendStringW")
	procMciErrorStr = winmm.NewProc("mciGetErrorStringW")
)

// mciMu 串行化 open/close：MCI 的别名是全局的，两次播放撞一起会互相踩。
var mciMu sync.Mutex

const mciAlias = "ttsmanager"

func mciCommand(cmd string) error {
	ptr, err := syscall.UTF16PtrFromString(cmd)
	if err != nil {
		return err
	}
	var buf [256]uint16
	code, _, _ := procMciSend.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		0,
	)
	if code == 0 {
		return nil
	}
	return errors.New(mciErrorText(uint32(code)))
}

func mciErrorText(code uint32) string {
	var buf [256]uint16
	ok, _, _ := procMciErrorStr.Call(uintptr(code), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if ok == 0 {
		return fmt.Sprintf("MCI 错误 %d", code)
	}
	return fmt.Sprintf("MCI 错误 %d: %s", code, syscall.UTF16ToString(buf[:]))
}

// playPath 播放一个音频文件，立刻返回（放完在后台关掉别名）。
func playPath(path string) error {
	mciMu.Lock()
	defer mciMu.Unlock()

	// 上次没关干净的别名先清掉，否则 open 会报「无法打开」
	_ = mciCommand("close " + mciAlias)
	if err := mciCommand(fmt.Sprintf("open %s alias %s", quoteMci(path), mciAlias)); err != nil {
		return err
	}
	if err := mciCommand("play " + mciAlias); err != nil {
		_ = mciCommand("close " + mciAlias)
		return err
	}

	go func() {
		// 轮询播放状态，放完了把别名关掉（不关会一直占着文件句柄）
		for i := 0; i < 60*10; i++ { // 最多盯 10 分钟
			time.Sleep(200 * time.Millisecond)
			mciMu.Lock()
			mode, err := mciStatus("mode")
			if err != nil || mode != "playing" {
				_ = mciCommand("close " + mciAlias)
				mciMu.Unlock()
				return
			}
			mciMu.Unlock()
		}
		mciMu.Lock()
		_ = mciCommand("close " + mciAlias)
		mciMu.Unlock()
	}()
	return nil
}

// stopPath 停掉正在播放的音频（顺带释放别名和文件句柄）。
func stopPath() {
	mciMu.Lock()
	defer mciMu.Unlock()
	_ = mciCommand("close " + mciAlias)
}

// playbackMode 问播放器现在在干什么：playing / stopped / paused…
func playbackMode() (string, error) { return mciStatus("mode") }

// mciStatus 取一个状态字符串（例如 mode → playing/stopped）。
func mciStatus(item string) (string, error) {
	ptr, err := syscall.UTF16PtrFromString("status " + mciAlias + " " + item)
	if err != nil {
		return "", err
	}
	var buf [128]uint16
	code, _, _ := procMciSend.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		0,
	)
	if code != 0 {
		return "", errors.New(mciErrorText(uint32(code)))
	}
	return strings.TrimSpace(syscall.UTF16ToString(buf[:])), nil
}

// quoteMci 给路径加引号（MCI 认双引号，不支持单引号）。
func quoteMci(path string) string {
	return `"` + strings.ReplaceAll(path, `"`, "") + `"`
}

var errNoAudio = errors.New("没有可播放的文件")
