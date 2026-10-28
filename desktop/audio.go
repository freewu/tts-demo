package main

import "os"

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
