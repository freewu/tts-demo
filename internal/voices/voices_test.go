package voices

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// makeWAV 造一段 16bit 单声道 PCM wav：秒数用来验证时长解析。
func makeWAV(t *testing.T, seconds float64) []byte {
	t.Helper()
	const rate = 16000
	frames := int(seconds * rate)
	data := make([]byte, frames*2)

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+len(data)))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))     // chunk 长度
	binary.Write(&buf, binary.LittleEndian, uint16(1))      // PCM
	binary.Write(&buf, binary.LittleEndian, uint16(1))      // 单声道
	binary.Write(&buf, binary.LittleEndian, uint32(rate))   // 采样率
	binary.Write(&buf, binary.LittleEndian, uint32(rate*2)) // byteRate
	binary.Write(&buf, binary.LittleEndian, uint16(2))      // blockAlign
	binary.Write(&buf, binary.LittleEndian, uint16(16))     // bits
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(len(data)))
	buf.Write(data)
	return buf.Bytes()
}

func newStore(t *testing.T) *Store {
	t.Helper()
	return New(filepath.Join(t.TempDir(), "voices"))
}

func TestSaveAndList(t *testing.T) {
	s := newStore(t)
	saved, err := s.Save("我的声音.wav", bytes.NewReader(makeWAV(t, 2)))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if !strings.HasPrefix(saved.ID, "clone-") || filepath.Ext(saved.ID) != ".wav" {
		t.Fatalf("id 应该形如 clone-<hash>.wav，实际 %q", saved.ID)
	}
	if saved.Name != "我的声音" {
		t.Fatalf("展示名应该保留原文件名，实际 %q", saved.Name)
	}
	if saved.DurationMS < 1900 || saved.DurationMS > 2100 {
		t.Fatalf("时长应该在 2000ms 左右，实际 %d", saved.DurationMS)
	}

	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != saved.ID {
		t.Fatalf("列表里应该有刚存的那条，实际 %+v", list)
	}
}

func TestSaveIsContentAddressed(t *testing.T) {
	s := newStore(t)
	raw := makeWAV(t, 1)
	first, err := s.Save("a.wav", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	second, err := s.Save("b.wav", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("同样内容应该落到同一个文件: %q vs %q", first.ID, second.ID)
	}
	list, _ := s.List()
	if len(list) != 1 {
		t.Fatalf("同样内容不该产生第二条，实际 %d", len(list))
	}
}

func TestSaveRejectsBadInput(t *testing.T) {
	s := newStore(t)
	if _, err := s.Save("a.txt", strings.NewReader("hi")); err == nil {
		t.Fatal("txt 应该被拒")
	}
	if _, err := s.Save("a.wav", bytes.NewReader(nil)); err == nil {
		t.Fatal("空文件应该被拒")
	}
	big := bytes.Repeat([]byte{0}, MaxBytes+1)
	if _, err := s.Save("a.wav", bytes.NewReader(big)); err == nil {
		t.Fatal("超过上限应该被拒")
	}
	// 被拒之后目录里不该留临时文件
	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("失败的上传不该留下文件，实际 %+v", list)
	}
}

func TestImportCopiesSource(t *testing.T) {
	s := newStore(t)
	src := filepath.Join(t.TempDir(), "ref.wav")
	if err := os.WriteFile(src, makeWAV(t, 3), 0o644); err != nil {
		t.Fatal(err)
	}
	item, err := s.Import(" \"" + src + "\" ")
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if item.Name != "ref" {
		t.Fatalf("展示名应该来自原文件名，实际 %q", item.Name)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("导入后文件应该还在: %v", err)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("删掉源文件不该影响库里的副本: %v", err)
	}
}

// TestNameSurvivesRefresh 展示名要活过「列表刷新」。
//
// 文件名是内容寻址的 clone-<sha1>.wav：只有 index.json 记着原名，
// 刷新后列表里才还叫「我的录音」，而不是掉成「克隆音色 abc123」——
// 后者看起来就像用户刚导入的取样被换成了另一条。
func TestNameSurvivesRefresh(t *testing.T) {
	s := newStore(t)
	src := filepath.Join(t.TempDir(), "我的录音.wav")
	if err := os.WriteFile(src, makeWAV(t, 2), 0o644); err != nil {
		t.Fatal(err)
	}
	item, err := s.Import(src)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if item.Name != "我的录音" {
		t.Fatalf("导入结果里的名字应该是原文件名，实际 %q", item.Name)
	}
	// 换一个 Store 实例（等价于「列表刷新」）也得还是这个名字
	fresh := New(s.Dir)
	list, err := fresh.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].Name != "我的录音" {
		t.Fatalf("刷新后名字应该还是「我的录音」，实际 %v", list)
	}

	// 删掉之后对照表也清掉，重新导入同内容还能重新起名
	if err := fresh.Delete(item.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if idx := fresh.readIndex(); len(idx) != 0 {
		t.Fatalf("删掉取样后对照表应该空了，实际 %v", idx)
	}
}

// TestWavDurationIgnoresBrokenByteRate MCI 存出来的 wav 头里 byteRate 是错的，
// 时长得按 采样率×声道×位深 自己算，不然 1.8 秒会显示成 7.8 秒。
func TestWavDurationIgnoresBrokenByteRate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mci.wav")
	data := makeWAV(t, 2) // 16kHz / 16bit / 单声道
	// 把 byteRate 改成错的（MCI 实测会把 48000 写成 11025 这种）
	off := 28 // fmt chunk 里 byteRate 的位置
	data[off], data[off+1], data[off+2], data[off+3] = 0x49, 0x2B, 0x00, 0x00
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	got := wavDurationMS(path)
	if got < 1900 || got > 2100 {
		t.Fatalf("时长应该约 2000ms，实际 %d（会不会在信 byteRate？）", got)
	}
}

func TestImportKeepsInsertionOrder(t *testing.T) {
	s := newStore(t)

	// 先放一段「去年录的」音频：它的 mtime 很旧，但刚导入的应该排最前面
	old := filepath.Join(t.TempDir(), "去年的录音.wav")
	if err := os.WriteFile(old, makeWAV(t, 2), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-400 * 24 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	first, err := s.Import(old)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}

	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != first.ID {
		t.Fatalf("刚导入的应该在列表里且只有这一条：%v", list)
	}
	if list[0].CreatedAt.Sub(past) < 300*24*time.Hour {
		t.Fatalf("排序时间应该用入库时间，不该沿用源文件的旧 mtime：%v", list[0].CreatedAt)
	}
}

func TestImportErrors(t *testing.T) {
	s := newStore(t)
	if _, err := s.Import("   "); err == nil {
		t.Fatal("空路径应该报错")
	}
	if _, err := s.Import(filepath.Join(t.TempDir(), "nope.wav")); err == nil {
		t.Fatal("不存在的文件应该报错")
	}
	dir := t.TempDir()
	if _, err := s.Import(dir); err == nil {
		t.Fatal("目录应该报错")
	}
}

func TestResolveBlocksEscape(t *testing.T) {
	s := newStore(t)
	saved, err := s.Save("a.wav", bytes.NewReader(makeWAV(t, 1)))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := s.Resolve(saved.ID); err != nil {
		t.Fatalf("正经 id 应该能解析: %v", err)
	}
	// 目录穿越：Base() 会把前缀吃掉，落到库目录里，解析得到库内路径
	got, err := s.Resolve("../../" + saved.ID)
	if err != nil {
		t.Fatalf("穿越写法应该被规整到库内而不是报错: %v", err)
	}
	if filepath.Dir(got) != s.Dir {
		t.Fatalf("解析结果应该留在库目录里，实际 %q", got)
	}
	if _, err := s.Resolve("nope.wav"); err == nil {
		t.Fatal("不存在的 id 应该报错")
	}
	if _, err := s.Resolve("bad.txt"); err == nil {
		t.Fatal("不支持的扩展名应该报错")
	}
}

func TestDelete(t *testing.T) {
	s := newStore(t)
	saved, err := s.Save("a.wav", bytes.NewReader(makeWAV(t, 1)))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := s.Delete(saved.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(saved.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("删完文件应该没了: %v", err)
	}
	if err := s.Delete(saved.ID); err == nil {
		t.Fatal("重复删除应该报错")
	}
}

func TestListSkipsOtherFiles(t *testing.T) {
	s := newStore(t)
	if _, err := s.Save("a.wav", bytes.NewReader(makeWAV(t, 1))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.Dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("只该列出音频，实际 %+v", list)
	}
}

func TestListMissingDir(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "not-created"))
	list, err := s.List()
	if err != nil {
		t.Fatalf("目录不存在不该报错: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("应该是空列表，实际 %+v", list)
	}
}

func TestDisplayName(t *testing.T) {
	cases := map[string]string{
		"clone-0123456789ab.wav": "克隆音色 0123456789ab",
		"我的录音.wav":               "我的录音",
		"ref.mp3":                "ref",
	}
	for in, want := range cases {
		if got := displayName(in); got != want {
			t.Fatalf("displayName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWavDurationMSHandlesOddChunks(t *testing.T) {
	// 在 fmt 和 data 之间插一个奇数长度的 LIST chunk 验证 padding 处理
	const rate = 8000
	frames := rate // 1 秒
	data := make([]byte, frames*2)

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+len(data)+9))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint32(rate))
	binary.Write(&buf, binary.LittleEndian, uint32(rate*2))
	binary.Write(&buf, binary.LittleEndian, uint16(2))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("LIST")
	binary.Write(&buf, binary.LittleEndian, uint32(5)) // 奇数长度
	buf.WriteString("abcde")
	buf.WriteByte(0) // padding
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(len(data)))
	buf.Write(data)

	path := filepath.Join(t.TempDir(), "odd.wav")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := wavDurationMS(path); got < 950 || got > 1050 {
		t.Fatalf("奇数 chunk 后面的 data 应该还能读到，时长 %d", got)
	}
}

func TestWavDurationMSIgnoresNonWav(t *testing.T) {
	dir := t.TempDir()
	if got := wavDurationMS(filepath.Join(dir, "a.mp3")); got != 0 {
		t.Fatalf("非 wav 应该返回 0，实际 %d", got)
	}
	broken := filepath.Join(dir, "broken.wav")
	if err := os.WriteFile(broken, []byte("RIFFxxxxWAVE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := wavDurationMS(broken); got != 0 {
		t.Fatalf("坏文件应该返回 0，实际 %d", got)
	}
	if got := wavDurationMS(filepath.Join(dir, "missing.wav")); got != 0 {
		t.Fatalf("不存在的文件应该返回 0，实际 %d", got)
	}
}

func TestCleanPathStripsQuotes(t *testing.T) {
	cases := map[string]string{
		`  "D:/ref.wav"  `:   "D:/ref.wav",
		"D:/ref.wav":         "D:/ref.wav",
		`"C:\Users\a\b.mp3"`: `C:\Users\a\b.mp3`,
		"   ":                "",
	}
	for in, want := range cases {
		if got := CleanPath(in); got != want {
			t.Errorf("CleanPath(%q) = %q，想要 %q", in, got, want)
		}
	}
}

func TestIsWAVAndConvertible(t *testing.T) {
	if !IsWAV("ref.WAV") || !IsWAV("a.wave") {
		t.Fatal("wav / wave（大小写都算）应该是 wav")
	}
	if IsWAV("a.mp3") {
		t.Fatal("mp3 不是 wav")
	}
	for _, name := range []string{"a.mp3", "a.M4A", "a.flac", "a.ogg", "a.wma", "a.amr"} {
		if !Convertible(name) {
			t.Errorf("%q 应该能先转成 wav", name)
		}
	}
	for _, name := range []string{"a.txt", "a.pdf", "a.exe", ""} {
		if Convertible(name) {
			t.Errorf("%q 不该被当成音频", name)
		}
	}
}

func TestImportConvertedKeepsOriginalName(t *testing.T) {
	store := newStore(t)
	dir := t.TempDir()
	wav := filepath.Join(dir, "voice-convert-9876.wav")
	if err := os.WriteFile(wav, makeWAV(t, 1.5), 0o644); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(dir, "采访片段.mp3")

	voice, err := store.ImportConverted(original, wav)
	if err != nil {
		t.Fatalf("ImportConverted: %v", err)
	}
	if voice.Name != "采访片段" {
		t.Fatalf("展示名要沿用原文件名，实际 %q", voice.Name)
	}
	if filepath.Ext(voice.ID) != ".wav" {
		t.Fatalf("入库的必须是 wav，实际 %q", voice.ID)
	}
	if voice.DurationMS < 1400 || voice.DurationMS > 1600 {
		t.Fatalf("时长应该从 wav 头算出来（约 1.5s），实际 %d", voice.DurationMS)
	}
	list, err := store.List()
	if err != nil || len(list) != 1 || list[0].ID != voice.ID {
		t.Fatalf("列表里应该有这一条，实际 %v, %v", list, err)
	}
}

func TestImportConvertedRejectsMissingWav(t *testing.T) {
	store := newStore(t)
	if _, err := store.ImportConverted("ref.mp3", filepath.Join(t.TempDir(), "nope.wav")); err == nil {
		t.Fatal("转好的 wav 不存在时应该报错")
	}
}
