package events

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEmitKeepsOnlyLatestProgressPerStage(t *testing.T) {
	bus := New(50)
	for percent := 10.0; percent <= 40; percent += 10 {
		value := percent
		bus.ProgressBytes("breeze-tts-2", "download", &value, "下载中", nil)
	}
	bus.Info("core", "一条真日志")
	bus.ProgressBytes("kokoro-82m", "download", nil, "另一个模型", nil)

	recent := bus.Recent(0)
	if len(recent) != 3 {
		t.Fatalf("同一 (source, stage) 只该留最新一条，实际 %d 条：%+v", len(recent), recent)
	}
	if recent[0].Percent == nil || *recent[0].Percent != 40 {
		t.Fatalf("留下的应该是最新进度：%+v", recent[0])
	}
	if recent[1].Type != TypeLog || recent[1].Message == nil || *recent[1].Message != "一条真日志" {
		t.Fatalf("日志被进度挤掉了：%+v", recent[1])
	}
}

func TestRingDropsOldestWhenFull(t *testing.T) {
	bus := New(3)
	for _, msg := range []string{"a", "b", "c", "d"} {
		bus.Info("core", msg)
	}
	recent := bus.Recent(10)
	if len(recent) != 3 {
		t.Fatalf("环形缓冲应该只保留 3 条，实际 %d", len(recent))
	}
	if *recent[0].Message != "b" || *recent[2].Message != "d" {
		t.Fatalf("应丢掉最旧的一条：%v", messages(recent))
	}
}

func TestRecentLimits(t *testing.T) {
	bus := New(10)
	for _, msg := range []string{"a", "b", "c"} {
		bus.Info("core", msg)
	}
	if got := messages(bus.Recent(2)); len(got) != 2 || got[0] != "b" || got[1] != "c" {
		t.Fatalf("Recent(2) = %v", got)
	}
	if got := bus.Recent(0); len(got) != 3 {
		t.Fatalf("Recent(0) 应返回全部：%d", len(got))
	}
	if got := bus.Recent(-1); len(got) != 3 {
		t.Fatalf("负数应返回全部：%d", len(got))
	}
	if got := New(10).Recent(0); len(got) != 0 {
		t.Fatalf("空总线应返回空：%d", len(got))
	}
}

func TestSubscribeReceivesEveryProgressAndCloses(t *testing.T) {
	bus := New(10)
	stream, cancel := bus.Subscribe()

	for percent := 1.0; percent <= 3; percent += 1 {
		value := percent
		bus.Progress("kokoro-82m", "load", &value, "加载中")
	}

	seen := 0
	deadline := time.After(2 * time.Second)
	for seen < 3 {
		select {
		case ev := <-stream:
			if ev.Type != TypeProgress {
				t.Fatalf("收到意外事件：%+v", ev)
			}
			seen++
		case <-deadline:
			t.Fatalf("只收到 %d 条事件（订阅者应收到每条，不受环形缓冲去重影响）", seen)
		}
	}

	cancel()
	select {
	case _, ok := <-stream:
		if ok {
			t.Fatal("取消后通道应被关闭")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后通道没关闭")
	}
	// 重复取消不该 panic
	cancel()
}

func TestDefaultCapacity(t *testing.T) {
	if got := New(0); got.capacity != 500 {
		t.Fatalf("capacity = %d, want 500", got.capacity)
	}
	if got := Default(); got.capacity != 500 {
		t.Fatalf("Default capacity = %d", got.capacity)
	}
}

func TestStatusAndEnvCarryPayload(t *testing.T) {
	bus := New(10)
	msg := "权重没下完"
	bus.Status("kokoro-82m", "error", &msg)
	bus.Env("missing", "还没建 venv")

	recent := bus.Recent(0)
	if recent[0].Type != TypeStatus || recent[0].State != "error" || recent[0].Model != "kokoro-82m" {
		t.Fatalf("status 事件不对：%+v", recent[0])
	}
	if recent[1].Type != TypeEnv || recent[1].State != "missing" || *recent[1].Message != "还没建 venv" {
		t.Fatalf("env 事件不对：%+v", recent[1])
	}
	if recent[0].Ts == 0 {
		t.Fatal("事件应该带时间戳")
	}
}

func TestFileSinkWritesDailyFile(t *testing.T) {
	dir := t.TempDir()
	sink, err := NewFileSink(dir)
	if err != nil {
		t.Fatalf("NewFileSink: %v", err)
	}
	bus := New(20)
	bus.SetSink(sink)

	bus.Info("core", "第一条日志")
	percent := 42.0
	bus.ProgressBytes("xtts-v2", "download", &percent, "下载中", nil)
	bus.Warn("pip", "装依赖失败")

	path := sink.File(time.Now())
	if filepath.Base(path) != time.Now().Format("2006-01-02")+".log" {
		t.Fatalf("按天分文件的名字不对：%s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读日志文件: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("应该有 3 行，实际 %d 行：\n%s", len(lines), raw)
	}
	if !strings.Contains(lines[0], "info") || !strings.Contains(lines[0], "core") || !strings.Contains(lines[0], "第一条日志") {
		t.Fatalf("日志行不对：%q", lines[0])
	}
	if !strings.Contains(lines[1], "xtts-v2/download") || !strings.Contains(lines[1], "42%") {
		t.Fatalf("进度行不对：%q", lines[1])
	}
	if !strings.Contains(lines[2], "warn") || !strings.Contains(lines[2], "pip") {
		t.Fatalf("warn 行不对：%q", lines[2])
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, time.Now().Format("2006-01-02")+" ") {
			t.Fatalf("每行都该带日期时间：%q", line)
		}
	}
}

func TestFileSinkRotatesByDay(t *testing.T) {
	sink, err := NewFileSink(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileSink: %v", err)
	}
	day1 := time.Date(2026, 10, 29, 23, 59, 0, 0, time.Local)
	day2 := day1.Add(2 * time.Minute)
	sink.Write(Event{Type: TypeLog, Ts: day1.UnixMilli(), Source: "core", Level: "info", Message: strPtr("昨天的")})
	sink.Write(Event{Type: TypeLog, Ts: day2.UnixMilli(), Source: "core", Level: "info", Message: strPtr("今天的")})
	defer sink.Close()

	first, err := os.ReadFile(filepath.Join(sink.Dir(), "2026-10-29.log"))
	if err != nil || !strings.Contains(string(first), "昨天的") {
		t.Fatalf("29 号的文件不对：%v / %s", err, first)
	}
	second, err := os.ReadFile(filepath.Join(sink.Dir(), "2026-10-30.log"))
	if err != nil || !strings.Contains(string(second), "今天的") {
		t.Fatalf("30 号的文件不对：%v / %s", err, second)
	}
}

func TestFileSinkSkipsRepeatedProgress(t *testing.T) {
	sink, err := NewFileSink(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileSink: %v", err)
	}
	now := time.Now().UnixMilli()
	sink.Write(Event{Type: TypeProgress, Ts: now, Source: "xtts", Stage: "download", Percent: floatPtr(40), Message: strPtr("下载中")})
	sink.Write(Event{Type: TypeProgress, Ts: now, Source: "xtts", Stage: "download", Percent: floatPtr(40), Message: strPtr("下载中")})
	sink.Write(Event{Type: TypeProgress, Ts: now, Source: "xtts", Stage: "download", Percent: floatPtr(41), Message: strPtr("下载中")})
	defer sink.Close()

	raw, err := os.ReadFile(sink.File(time.Now()))
	if err != nil {
		t.Fatalf("读日志文件: %v", err)
	}
	if lines := strings.Split(strings.TrimSpace(string(raw)), "\n"); len(lines) != 2 {
		t.Fatalf("重复的进度不该写第二遍，实际 %d 行：\n%s", len(lines), raw)
	}
}

func floatPtr(value float64) *float64 { return &value }

// TestFileSinkDoesNotHoldFileOpen 盯的是 Windows：写日志时把文件一直开着，
// 用户就删不掉数据目录（测试里是 TempDir 清理失败）。写完就该放手。
func TestFileSinkDoesNotHoldFileOpen(t *testing.T) {
	sink, err := NewFileSink(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileSink: %v", err)
	}
	sink.Write(Event{Type: TypeLog, Ts: time.Now().UnixMilli(), Source: "core", Level: "info", Message: strPtr("写完就该关")})

	path := sink.File(time.Now())
	if _, err := os.ReadFile(path); err != nil {
		t.Fatalf("日志没写出去：%v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("日志文件应该能直接删（没常驻句柄）：%v", err)
	}
}
func messages(list []Event) []string {
	out := make([]string, 0, len(list))
	for _, ev := range list {
		if ev.Message != nil {
			out = append(out, *ev.Message)
		}
	}
	return out
}
