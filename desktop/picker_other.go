//go:build !windows

package main

import (
	"errors"
)

// pickAudioFileImpl 在非 Windows 平台上还没实现（桌面壳目前只发 Windows 版）。
//
// 返回空串表示「没选」，调用方会安静跳过；用户仍可以把路径粘到输入框里。
func pickAudioFileImpl(string) (string, error) {
	return "", errors.New("这个平台还没有系统文件选择框，请把音频路径粘到下面的输入框里")
}
