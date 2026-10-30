package core

// 参考音频入库：用户挑的文件不一定是 wav，先把格式统一掉。
//
// 零样本克隆真正吃的是「一段几秒的人声」，但文件选择器里挑出来的常常是
// 手机录音的 m4a、网上下的 mp3。各引擎解码这些格式的能力参差不齐
// （libsndfile 版本、torchcodec 装没装），所以入库前先转成 16bit PCM
// 单声道 wav，之后所有引擎读到的都是同一种东西。
//
// 转换本身交给 venv 里的 python（`tts_worker.convert`）：解码器排队顺序
// 是 soundfile → 标准库 wave → 系统 ffmpeg，Go 这边不用为了几种压缩格式
// 拉一堆解码依赖。转码进度按 JSONL 事件回报，界面显示「正在转换 …」。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bluefrog/tts-manager/internal/events"
	"github.com/bluefrog/tts-manager/internal/pyenv"
	"github.com/bluefrog/tts-manager/internal/voices"
)

// convertTimeout 是一次转码的上限：参考音频只有几秒，两分钟已经很宽松。
const convertTimeout = 2 * time.Minute

// convertAudio 把任意音频转成 wav。测试里换成假的，不用真跑 python。
var convertAudio = func(env *pyenv.Env, in, out string, bus *events.EventBus) error {
	if env == nil {
		return errors.New("没有 python 环境")
	}
	python := env.VenvPython()
	if !pyenv.FileExists(python) {
		return fmt.Errorf(
			"要把 %s 转成 wav 得先用 python 环境：%s 还不存在（到「Python 环境」页装一下，或者自己先转成 wav）",
			filepath.Base(in), python,
		)
	}

	ctx, cancel := context.WithTimeout(context.Background(), convertTimeout)
	defer cancel()

	cmd := env.ConvertCommand(in, out)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("无法读取转码输出: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("无法读取转码输出: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动转码失败（%s）: %w", python, err)
	}

	// stderr 是解码器的抱怨（libsndfile / ffmpeg 的日志），失败时有用；
	// python 自己的报错走 stdout 的 {"type":"error"}，那句话更好懂，优先用它。
	var noise strings.Builder
	var failure string
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanJSONL(stdout, func(line string) {
			var ev struct {
				Type    string   `json:"type"`
				Message string   `json:"message"`
				Percent *float64 `json:"percent"`
			}
			if json.Unmarshal([]byte(line), &ev) != nil {
				return
			}
			switch ev.Type {
			case "progress":
				if ev.Message != "" && bus != nil {
					bus.Info("voices", ev.Message)
				}
			case "error":
				failure = ev.Message
			}
		})
	}()
	scanLinesInto(stderr, &noise)

	waitErr := cmd.Wait()
	<-done
	if ctx.Err() != nil {
		return errors.New("转码超时（超过 2 分钟），这个文件可能太大了")
	}
	if waitErr != nil {
		if failure != "" {
			return fmt.Errorf("转成 wav 失败: %s", failure)
		}
		if msg := lastError(noise.String()); msg != "" {
			return fmt.Errorf("转成 wav 失败: %s", msg)
		}
		return fmt.Errorf("转成 wav 失败: %w", waitErr)
	}
	if failure != "" { // 报了错但退出码是 0（不该发生，防一手）
		return fmt.Errorf("转成 wav 失败: %s", failure)
	}
	if info, err := os.Stat(out); err != nil || info.Size() == 0 {
		return errors.New("转成 wav 失败：没有生成文件")
	}
	return nil
}

// scanJSONL 逐行喂给 each，超长行（ffmpeg 的进度条）直接丢掉。
func scanJSONL(r io.Reader, each func(string)) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		each(scanner.Text())
	}
}

// scanLinesInto 把输出追加到 sink（只留最后一段，够报错了）。
func scanLinesInto(r io.Reader, sink *strings.Builder) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if sink.Len() > 8*1024 {
			sink.Reset()
		}
		sink.WriteString(line + "\n")
	}
}

// lastError 从 stderr 里挑最后一条看起来像错误的行。
func lastError(noise string) string {
	lines := strings.Split(strings.TrimSpace(noise), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		// python 的 traceback 尾巴（"ConvertError: 读不了这个音频：…"）最好懂
		if idx := strings.LastIndex(line, "ConvertError: "); idx >= 0 {
			return line[idx+len("ConvertError: "):]
		}
		if strings.HasPrefix(line, "Traceback") {
			continue
		}
		if strings.Contains(line, "Error") || strings.Contains(line, "error") {
			return line
		}
	}
	return ""
}

// importVoiceFile 把一个本机文件（用户挑的 / 上传落盘的）导入参考音频库。
//
// 不是 wav 就先转成 wav 再存：库里只留引擎一定能读的东西。
func (c *Core) importVoiceFile(path, displayName string) (voices.Voice, error) {
	if c.Voices == nil {
		return voices.Voice{}, errors.New("参考音频目录没初始化")
	}
	path = voices.CleanPath(path)
	if path == "" {
		return voices.Voice{}, fmt.Errorf("%w：请先选一个音频文件", voices.ErrBadInput)
	}
	info, err := os.Stat(path)
	if err != nil {
		return voices.Voice{}, fmt.Errorf("%w：找不到这个文件 %s", voices.ErrBadInput, path)
	}
	if info.IsDir() {
		return voices.Voice{}, fmt.Errorf("%w：这是个目录，不是音频文件 %s", voices.ErrBadInput, path)
	}
	if info.Size() == 0 {
		return voices.Voice{}, fmt.Errorf("%w：这个文件是空的 %s", voices.ErrBadInput, path)
	}
	if info.Size() > voices.MaxBytes {
		return voices.Voice{}, fmt.Errorf("%w：体积超限（上限 %d MiB）", voices.ErrBadInput, voices.MaxBytes>>20)
	}
	if !voices.Convertible(path) {
		return voices.Voice{}, fmt.Errorf(
			"%w：认不出 %q 这种格式，支持 wav / mp3 / flac / ogg / m4a / aac / wma",
			voices.ErrBadInput, strings.ToLower(filepath.Ext(path)),
		)
	}

	// 已经是 wav：直接复制，少一次解码
	if voices.IsWAV(path) {
		voice, err := c.Voices.Import(path)
		if err != nil {
			return voices.Voice{}, err
		}
		if displayName != "" {
			voice.Name = voices.DisplayNameFor(displayName)
		}
		c.logVoices("已导入参考音频：" + voice.ID)
		return voice, nil
	}

	name := filepath.Base(path)
	c.logVoices("正在把 " + name + " 转成 wav…")
	wavPath, err := c.convertToWav(path)
	if err != nil {
		return voices.Voice{}, err
	}
	defer os.Remove(wavPath)

	voice, err := c.Voices.ImportConverted(path, wavPath)
	if err != nil {
		return voices.Voice{}, err
	}
	if displayName != "" {
		voice.Name = voices.DisplayNameFor(displayName)
	}
	c.logVoices(fmt.Sprintf("已把 %s 转成 wav 并入库：%s（%d KiB）", name, voice.ID, voice.Size>>10))
	return voice, nil
}

// convertToWav 转出一个临时 wav，调用方负责删。
func (c *Core) convertToWav(src string) (string, error) {
	dir := ""
	if c.Paths != nil {
		dir = c.Paths.Root
	}
	tmp, err := os.CreateTemp(dir, "voice-convert-*.wav")
	if err != nil {
		return "", fmt.Errorf("创建临时文件失败: %w", err)
	}
	out := tmp.Name()
	tmp.Close()
	// python 会自己覆盖写，先删掉免得它以为已经存在
	_ = os.Remove(out)

	if err := convertAudio(c.Env, src, out, c.Events); err != nil {
		_ = os.Remove(out)
		return "", err
	}
	return out, nil
}

// logVoices 写一条 voices 来源的日志（没有事件总线时安静跳过）。
func (c *Core) logVoices(message string) {
	if c.Events != nil {
		c.Events.Info("voices", message)
	}
}
