package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// playAudio 用系统播放器放一段音频：Windows 走 Media.SoundPlayer（只支持 wav），
// macOS 用 afplay，Linux 依次试 paplay / aplay / ffplay。
func playAudio(path string) error {
	if path == "" {
		return errors.New("没有可播放的文件")
	}
	// 测试里别真的去开播放器。
	if os.Getenv("TTS_NO_PLAY") != "" {
		return nil
	}
	switch runtime.GOOS {
	case "windows":
		quoted := strings.ReplaceAll(path, "'", "''")
		cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			fmt.Sprintf("$p = New-Object Media.SoundPlayer '%s'; $p.PlaySync()", quoted))
		return cmd.Start()
	case "darwin":
		return exec.Command("afplay", path).Start()
	default:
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
}
