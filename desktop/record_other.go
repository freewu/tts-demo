//go:build !windows

package main

import "errors"

// 录音只有 Windows 壳实现（MCI 的 waveaudio 设备）；其它平台的壳里不露出按钮。
var errNoRecord = errors.New("这个平台暂不支持录制参考音频")

func startRecording() error      { return errNoRecord }
func stopRecording(string) error { return errNoRecord }
func cancelRecording()           {}
func isRecording() bool          { return false }
func audioSupported() bool       { return false }
