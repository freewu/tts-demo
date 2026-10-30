package core

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bluefrog/tts-manager/internal/events"
	"github.com/bluefrog/tts-manager/internal/pyenv"
	"github.com/bluefrog/tts-manager/internal/voices"
)

var errTestConvert = errors.New("解码失败：这个容器里没有音频流")

// stubConvert 把 convertAudio 换成假的：记下调用参数，把一段 wav 写到 out。
func stubConvert(t *testing.T, wav []byte) *[]string {
	t.Helper()
	var calls []string
	orig := convertAudio
	convertAudio = func(_ *pyenv.Env, in, out string, _ *events.EventBus) error {
		calls = append(calls, in)
		return os.WriteFile(out, wav, 0o644)
	}
	t.Cleanup(func() { convertAudio = orig })
	return &calls
}

func TestImportVoiceConvertsNonWAV(t *testing.T) {
	c := newCore(t)
	calls := stubConvert(t, testWAV(2))

	src := filepath.Join(t.TempDir(), "手机录音.m4a")
	if err := os.WriteFile(src, []byte("not really aac"), 0o644); err != nil {
		t.Fatal(err)
	}

	voice, err := c.ImportVoice(src)
	if err != nil {
		t.Fatalf("ImportVoice: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0] != src {
		t.Fatalf("应该拿原文件去转码，实际 %v", *calls)
	}
	if !strings.HasSuffix(voice.ID, ".wav") {
		t.Fatalf("入库的应该是 wav，实际 %q", voice.ID)
	}
	if voice.Name != "手机录音" {
		t.Fatalf("展示名要沿用原文件名，实际 %q", voice.Name)
	}
	if voice.DurationMS < 1900 || voice.DurationMS > 2100 {
		t.Fatalf("时长应该按转好的 wav 算出来（约 2s），实际 %d", voice.DurationMS)
	}

	// 临时 wav 不该留下
	entries, _ := os.ReadDir(c.Paths.Root)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "voice-convert-") {
			t.Fatalf("转码的临时文件没删：%s", entry.Name())
		}
	}

	list, err := c.ListVoices()
	if err != nil || len(list) != 1 {
		t.Fatalf("库里应该只有一条，实际 %v, %v", list, err)
	}

	// 日志里能看出「转了」
	var logs []string
	for _, ev := range c.Events.Recent(50) {
		if ev.Source == "voices" && ev.Message != nil {
			logs = append(logs, *ev.Message)
		}
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "转成 wav") {
		t.Fatalf("日志应该说明做了转换，实际：\n%s", joined)
	}
}

func TestImportVoiceWAVSkipsConverter(t *testing.T) {
	c := newCore(t)
	calls := stubConvert(t, testWAV(1))

	src := filepath.Join(t.TempDir(), "ref.wav")
	if err := os.WriteFile(src, testWAV(1), 0o644); err != nil {
		t.Fatal(err)
	}
	voice, err := c.ImportVoice(src)
	if err != nil {
		t.Fatalf("ImportVoice: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("已经是 wav 就别再转一遍，实际调了 %v", *calls)
	}
	if voice.Name != "ref" {
		t.Fatalf("展示名应该是 ref，实际 %q", voice.Name)
	}
}

func TestImportVoiceConvertFailureKeepsLibraryClean(t *testing.T) {
	c := newCore(t)
	orig := convertAudio
	convertAudio = func(_ *pyenv.Env, _, _ string, _ *events.EventBus) error {
		return errTestConvert
	}
	t.Cleanup(func() { convertAudio = orig })

	src := filepath.Join(t.TempDir(), "broken.mp3")
	if err := os.WriteFile(src, []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ImportVoice(src); err == nil {
		t.Fatal("转码失败时应该报错")
	}
	list, err := c.ListVoices()
	if err != nil || len(list) != 0 {
		t.Fatalf("转码失败不该留下半条记录，实际 %v, %v", list, err)
	}
}

func TestImportVoiceRejectsUnknownFormat(t *testing.T) {
	c := newCore(t)
	src := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(src, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := c.ImportVoice(src)
	if err == nil {
		t.Fatal("txt 应该被挡下来")
	}
	if !strings.Contains(err.Error(), "认不出") {
		t.Fatalf("错误话术要说得明白，实际 %q", err)
	}
}

func TestImportVoiceRejectsEmptyFile(t *testing.T) {
	c := newCore(t)
	src := filepath.Join(t.TempDir(), "empty.wav")
	if err := os.WriteFile(src, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ImportVoice(src); err == nil {
		t.Fatal("空文件应该被挡下来")
	}
}

func TestSaveVoiceConvertsUpload(t *testing.T) {
	c := newCore(t)
	calls := stubConvert(t, testWAV(3))

	voice, err := c.SaveVoice("语音备忘.m4a", bytes.NewReader([]byte("fake aac")))
	if err != nil {
		t.Fatalf("SaveVoice: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("上传的非 wav 也要转一次，实际 %v", *calls)
	}
	if !strings.HasSuffix(voice.ID, ".wav") || voice.Name != "语音备忘" {
		t.Fatalf("入库的应该是 wav + 原展示名，实际 %q / %q", voice.ID, voice.Name)
	}
	if voice.DurationMS < 2900 || voice.DurationMS > 3100 {
		t.Fatalf("时长应该约 3s，实际 %d", voice.DurationMS)
	}
}

func TestSaveVoiceRejectsUnsupportedName(t *testing.T) {
	c := newCore(t)
	_, err := c.SaveVoice("readme.txt", strings.NewReader("hi"))
	if err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("应该说不支持这个格式，实际 %v", err)
	}
}

// ImportConverted 让 wav 沿用原始展示名（voices 包自己的测试也钉了一遍，
// 这里验一下 core 传的是原文件名而不是临时文件名）。
func TestImportConvertedKeepsOriginalName(t *testing.T) {
	c := newCore(t)
	if c.Voices == nil {
		t.Skip("没有参考音频目录")
	}
	wav := filepath.Join(t.TempDir(), "tmp-1234.wav")
	if err := os.WriteFile(wav, testWAV(1), 0o644); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(t.TempDir(), "采访片段.mp3")

	voice, err := c.Voices.ImportConverted(original, wav)
	if err != nil {
		t.Fatalf("ImportConverted: %v", err)
	}
	if voice.Name != "采访片段" {
		t.Fatalf("展示名应该是原文件名，实际 %q", voice.Name)
	}
	if !voices.IsWAV(voice.ID) {
		t.Fatalf("库里存的必须是 wav，实际 %q", voice.ID)
	}
}

// ---------------------------------------------------------------- 真跑一次 python

// repoPythonDir 找到仓库里的 python/（PYTHONPATH 要指到它才能 import tts_worker）。
func repoPythonDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Skip("拿不到当前文件路径")
	}
	dir := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(file))), "python")
	if _, err := os.Stat(filepath.Join(dir, "tts_worker", "convert.py")); err != nil {
		t.Skipf("仓库里没有 python/tts_worker/convert.py：%v", err)
	}
	return dir
}

// fakeVenv 造一个「够用」的 venv：bin/python 直接指向系统解释器。
func fakeVenv(t *testing.T, python string) *pyenv.Env {
	t.Helper()
	venv := t.TempDir()
	bin := filepath.Join(venv, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(python, filepath.Join(bin, "python")); err != nil {
		t.Fatalf("建 venv 软链接失败: %v", err)
	}
	return pyenv.New(repoPythonDir(t), venv)
}

// TestConvertAudioRealPython 真去跑一次 `tts_worker.convert`。
//
// 前面那些用例把 convertAudio 换成了假的，验的是 core 的流程；这条反过来
// 验 Go 这边解析 JSONL 进度、捞 python 的报错有没有写错 —— 没有系统 python
// 时直接跳过（CI 里可能没有）。
func TestConvertAudioRealPython(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		if python, err = exec.LookPath("python"); err != nil {
			t.Skip("没有可用的 python3 / python")
		}
	}
	env := fakeVenv(t, python)

	src := filepath.Join(t.TempDir(), "ref.wav")
	if err := os.WriteFile(src, testWAV(1), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out.wav")

	bus := events.New(64)
	if err := convertAudio(env, src, out, bus); err != nil {
		t.Fatalf("真跑 python 转码失败: %v", err)
	}
	wav, err := os.ReadFile(out)
	if err != nil || len(wav) != len(testWAV(1)) {
		t.Fatalf("转出来的 wav 不对：%d 字节，%v", len(wav), err)
	}

	var messages []string
	for _, ev := range bus.Recent(20) {
		if ev.Message != nil {
			messages = append(messages, *ev.Message)
		}
	}
	joined := strings.Join(messages, "\n")
	if !strings.Contains(joined, "正在读取") || !strings.Contains(joined, "已写出 wav") {
		t.Fatalf("进度事件没转成日志：\n%s", joined)
	}
}

// TestConvertAudioRealPythonFailure 坏文件：python 的抱怨要变成人话，别把
// traceback 整段丢给用户。
func TestConvertAudioRealPythonFailure(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		if python, err = exec.LookPath("python"); err != nil {
			t.Skip("没有可用的 python3 / python")
		}
	}
	env := fakeVenv(t, python)

	src := filepath.Join(t.TempDir(), "broken.mp3")
	if err := os.WriteFile(src, []byte("definitely not audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out.wav")

	err = convertAudio(env, src, out, events.New(8))
	if err == nil {
		t.Fatal("坏文件应该报错")
	}
	text := err.Error()
	if !strings.Contains(text, "读不了这个音频") {
		t.Fatalf("错误里应该有 python 的原话，实际 %q", text)
	}
	if strings.Contains(text, "Traceback") {
		t.Fatalf("不该把整段 traceback 甩给用户：%q", text)
	}
}
