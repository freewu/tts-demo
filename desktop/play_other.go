//go:build !windows

package main

import (
	"errors"
	"os/exec"
	"runtime"
)

var errNoAudio = errors.New("没有可播放的文件")

// playPath 用系统播放器放：macOS 用 afplay，Linux 依次试 paplay / aplay / ffplay。
func playPath(path string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("afplay", path).Start()
	}
	candidates := [][]string{
		{"paplay", path},
		{"aplay", "-q", path},
		{"ffplay", "-nodisp", "-autoexit", "-loglevel", "quiet", path},
	}
	for _, c := range candidates {
		if bin, err := exec.LookPath(c[0]); err == nil {
			return exec.Command(bin, c[1:]...).Start()
		}
	}
	return errors.New("系统里没有 paplay / aplay / ffplay，无法播放")
}

// stopPath 在非 Windows 上做不到（playPath 起的是独立进程，不归我们管）。
func stopPath() {}

// playbackMode 非 Windows 上不知道外面播放器的状态。
func playbackMode() (string, error) { return "", errNoAudio }
