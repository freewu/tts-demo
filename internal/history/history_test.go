package history

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluefrog/tts-manager/internal/paths"
)

func newPaths(t *testing.T) *paths.Paths {
	t.Helper()
	p, err := paths.WithRoot(t.TempDir())
	if err != nil {
		t.Fatalf("WithRoot: %v", err)
	}
	return p
}

func writeAudio(t *testing.T, dir, name string, payload string, at time.Time) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(payload), 0o644); err != nil {
		t.Fatalf("写音频: %v", err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatalf("改 mtime: %v", err)
	}
	return path
}

func TestRecordThenList(t *testing.T) {
	p := newPaths(t)
	audio := writeAudio(t, p.OutDir(), "kokoro-82m-1.wav", "RIFF....", time.Now())

	model, voice, text := "kokoro-82m", "zf_xiaoxiao", "你好"
	rate := uint32(24000)
	duration := uint64(1200)
	if err := Record(audio, Meta{Model: &model, Voice: &voice, Text: &text, SampleRate: &rate, DurationMS: &duration}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := os.Stat(Sidecar(audio)); err != nil {
		t.Fatalf("sidecar 没写出来：%v", err)
	}

	list := List(p, 0)
	if len(list) != 1 {
		t.Fatalf("生成记录应该有 1 条，实际 %d", len(list))
	}
	entry := list[0]
	if entry.File != "kokoro-82m-1.wav" || entry.AudioURL != "/audio/kokoro-82m-1.wav" {
		t.Fatalf("条目字段不对：%+v", entry)
	}
	if entry.Bytes != uint64(len("RIFF....")) {
		t.Fatalf("体积不对：%d", entry.Bytes)
	}
	if entry.Meta.Model == nil || *entry.Meta.Model != "kokoro-82m" {
		t.Fatalf("sidecar 元信息没读进来：%+v", entry.Meta)
	}
	if entry.Meta.SampleRate == nil || *entry.Meta.SampleRate != 24000 {
		t.Fatalf("采样率不对：%+v", entry.Meta)
	}
}

func TestListSortsNewestFirstAndLimits(t *testing.T) {
	p := newPaths(t)
	base := time.Now().Add(-time.Hour)
	writeAudio(t, p.OutDir(), "old.wav", "a", base)
	writeAudio(t, p.OutDir(), "mid.mp3", "b", base.Add(30*time.Minute))
	writeAudio(t, p.OutDir(), "new.flac", "c", base.Add(time.Minute*45))
	// 非音频文件不该出现在记录里
	writeAudio(t, p.OutDir(), "notes.txt", "d", base.Add(time.Hour))

	list := List(p, 0)
	if len(list) != 3 {
		t.Fatalf("只该列出音频，实际 %d", len(list))
	}
	if list[0].File != "new.flac" || list[1].File != "mid.mp3" || list[2].File != "old.wav" {
		t.Fatalf("排序不对（新的在前）：%v", names(list))
	}
	if limited := List(p, 2); len(limited) != 2 || limited[0].File != "new.flac" {
		t.Fatalf("limit 没生效：%v", names(limited))
	}
}

func TestListWithoutSidecarStillListed(t *testing.T) {
	p := newPaths(t)
	writeAudio(t, p.OutDir(), "bare.wav", "a", time.Now())

	list := List(p, 0)
	if len(list) != 1 {
		t.Fatalf("没有 sidecar 的老文件也该列出来：%d", len(list))
	}
	if list[0].Meta.Model != nil {
		t.Fatalf("没 sidecar 时元信息应为空：%+v", list[0].Meta)
	}
}

func TestListOnMissingDir(t *testing.T) {
	p := newPaths(t)
	empty := t.TempDir()
	if err := os.RemoveAll(p.OutDir()); err != nil {
		t.Fatalf("删目录: %v", err)
	}
	if got := List(p, 0); len(got) != 0 {
		t.Fatalf("目录不存在时应该返回空列表：%v", got)
	}
	_ = empty
}

func TestRemoveDeletesAudioAndSidecar(t *testing.T) {
	p := newPaths(t)
	audio := writeAudio(t, p.OutDir(), "kokoro-82m-1.wav", "a", time.Now())
	if err := os.WriteFile(Sidecar(audio), []byte("{}"), 0o644); err != nil {
		t.Fatalf("写 sidecar: %v", err)
	}

	if err := Remove(p, "kokoro-82m-1.wav"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(audio); !os.IsNotExist(err) {
		t.Fatal("音频没删掉")
	}
	if _, err := os.Stat(Sidecar(audio)); !os.IsNotExist(err) {
		t.Fatal("sidecar 没删掉")
	}
	// 再删一次不报错（幂等）
	if err := Remove(p, "kokoro-82m-1.wav"); err != nil {
		t.Fatalf("重复删应该成功：%v", err)
	}
}

func TestRemoveRejectsEscapeAndNonAudio(t *testing.T) {
	p := newPaths(t)
	outside := filepath.Join(filepath.Dir(p.OutDir()), "keep.wav")
	if err := os.WriteFile(outside, []byte("a"), 0o644); err != nil {
		t.Fatalf("写外部文件: %v", err)
	}

	for _, name := range []string{"", "..", "../keep.wav", `sub\a.wav`, "notes.txt"} {
		if err := Remove(p, name); err == nil {
			t.Fatalf("%q 应该被拒绝", name)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("产物目录外的文件不该被删")
	}
}

func names(list []Entry) []string {
	out := make([]string, 0, len(list))
	for _, entry := range list {
		out = append(out, entry.File)
	}
	return out
}
