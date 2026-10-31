//go:build windows

package main

import (
	"encoding/binary"
	"fmt"
	"os"
)

// 录音走 MCI 的 waveaudio 设备（和播放共用 winmm）。
//
// MCI 是「命令字符串 + 别名」的模型，录音是四步：
//
//	open new type waveaudio alias ttsrec   → 打开话筒
//	set ttsrec ... samplespersec 24000     → 定格式（必须在 record 之前）
//	record ttsrec                          → 开始（异步，立刻返回）
//	stop + save ttsrec "x.wav" + close     → 停、存盘、释放
const recAlias = "ttsrec"

// 录音是全局独占的：设备只有一个，界面上的按钮状态也只有一个。
var recording bool

// recordStubbed 说这次要不要假录音：UI 测试跑在真机上，不能真去占麦克风。
func recordStubbed() bool { return os.Getenv("TTS_NO_RECORD") != "" }

// stubWAV 造一段 1 秒 24kHz 16bit 单声道的静音 wav（假录音的产物）。
func stubWAV() []byte {
	const rate = 24000
	data := make([]byte, rate*2)
	out := make([]byte, 0, 44+len(data))
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(36+len(data)))
	out = append(out, "WAVEfmt "...)
	out = binary.LittleEndian.AppendUint32(out, 16)
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = binary.LittleEndian.AppendUint32(out, rate)
	out = binary.LittleEndian.AppendUint32(out, rate*2)
	out = binary.LittleEndian.AppendUint16(out, 2)
	out = binary.LittleEndian.AppendUint16(out, 16)
	out = append(out, "data"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	return append(out, data...)
}

// startRecording 打开话筒开始录音。
func startRecording() error {
	if recordStubbed() {
		mciMu.Lock()
		defer mciMu.Unlock()
		recording = true
		return nil
	}
	mciMu.Lock()
	defer mciMu.Unlock()
	if recording {
		return nil
	}
	// 先停掉播放：边放边录会把扬声器里的声音也录进去
	_ = mciCommand("close " + mciAlias)
	_ = mciCommand("close " + recAlias)
	if err := mciCommand("open new type waveaudio alias " + recAlias); err != nil {
		return fmt.Errorf("打不开录音设备：%v（系统设置里看看话筒有没有被禁用）", err)
	}
	// 统一成 24kHz / 16bit / 单声道：和克隆引擎最合拍（ChatTTS 本身就是 24k），
	// 也免得录出 8bit 那种底噪很大的格式。
	setup := "set " + recAlias + " time format ms bitspersample 16 channels 1 samplespersec 24000"
	if err := mciCommand(setup); err != nil {
		_ = mciCommand("close " + recAlias)
		return fmt.Errorf("设置录音格式失败：%v", err)
	}
	if err := mciCommand("record " + recAlias); err != nil {
		_ = mciCommand("close " + recAlias)
		return fmt.Errorf("开始录音失败：%v（检查一下系统隐私设置里的「麦克风」权限）", err)
	}
	recording = true
	return nil
}

// stopRecording 停止录音并把结果存到 path（wav）。
func stopRecording(path string) error {
	if recordStubbed() {
		mciMu.Lock()
		recording = false
		mciMu.Unlock()
		return os.WriteFile(path, stubWAV(), 0o644)
	}
	mciMu.Lock()
	defer mciMu.Unlock()
	if !recording {
		return fmt.Errorf("当前没有在录音")
	}
	recording = false
	defer func() { _ = mciCommand("close " + recAlias) }()
	if err := mciCommand("stop " + recAlias); err != nil {
		return err
	}
	if err := mciCommand("save " + recAlias + " " + quoteMci(path)); err != nil {
		return fmt.Errorf("保存录音失败：%v", err)
	}
	return nil
}

// cancelRecording 丢掉正在录的内容。
func cancelRecording() {
	mciMu.Lock()
	defer mciMu.Unlock()
	if !recording {
		return
	}
	recording = false
	_ = mciCommand("stop " + recAlias)
	_ = mciCommand("close " + recAlias)
}

// isRecording 说现在是不是在录音。
func isRecording() bool {
	mciMu.Lock()
	defer mciMu.Unlock()
	return recording
}

// audioSupported 说这个平台能不能录音（其它平台的桌面壳里不露出这个按钮）。
func audioSupported() bool { return true }
