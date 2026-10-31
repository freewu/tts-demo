package main

import (
	"os"
	"sync"
	"time"
)

// playAudio 用系统播放器放一段音频。
//
// 注意：产物不只是 wav —— edge-tts 直接给 mp3，Media.SoundPlayer 只认 wav，
// 之前点播放「没反应」就是因为它。具体实现分平台（play_windows.go / play_other.go）。
func playAudio(path string) error {
	if path == "" {
		return errNoAudio
	}
	// 测试里别真的去开播放器。
	if os.Getenv("TTS_NO_PLAY") != "" {
		return nil
	}
	return playPath(path)
}

// ---------------------------------------------------------------- 试听参考音频

// voicePlay 记住「正在试听哪一条参考音频」：参考音频和合成产物共用同一个
// MCI 别名，只有记着路径才能把 ▶ 变成 ■、并在放完后自动复原。
var voicePlay struct {
	mu   sync.Mutex
	path string
}

// playVoiceClip 试听一段参考音频（会先停掉上一次播放）。
func playVoiceClip(path string) error {
	stopVoiceClip()
	if err := playAudio(path); err != nil { // 走 playAudio：测试里 TTS_NO_PLAY 会短路
		return err
	}
	voicePlay.mu.Lock()
	voicePlay.path = path
	voicePlay.mu.Unlock()
	go func() {
		// 盯状态而不是等固定时长：用户拖进度条 / 提前关闭都能立刻复原
		for i := 0; i < 3000; i++ { // 最多盯 10 分钟
			time.Sleep(200 * time.Millisecond)
			if mode, err := playbackMode(); err != nil || mode != "playing" {
				break
			}
		}
		voicePlay.mu.Lock()
		if voicePlay.path == path {
			voicePlay.path = ""
		}
		voicePlay.mu.Unlock()
	}()
	return nil
}

// currentVoiceClip 返回正在试听的参考音频路径（空 = 没在放）。
func currentVoiceClip() string {
	voicePlay.mu.Lock()
	defer voicePlay.mu.Unlock()
	return voicePlay.path
}

// stopVoiceClip 停掉参考音频的试听。
func stopVoiceClip() {
	voicePlay.mu.Lock()
	had := voicePlay.path != ""
	voicePlay.path = ""
	voicePlay.mu.Unlock()
	if had {
		stopPath()
	}
}
