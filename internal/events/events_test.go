package events

import (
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
	bus.ProgressBytes("mock", "download", nil, "另一个模型", nil)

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
		bus.Progress("mock", "load", &value, "加载中")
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
	bus.Status("mock", "error", &msg)
	bus.Env("missing", "还没建 venv")

	recent := bus.Recent(0)
	if recent[0].Type != TypeStatus || recent[0].State != "error" || recent[0].Model != "mock" {
		t.Fatalf("status 事件不对：%+v", recent[0])
	}
	if recent[1].Type != TypeEnv || recent[1].State != "missing" || *recent[1].Message != "还没建 venv" {
		t.Fatalf("env 事件不对：%+v", recent[1])
	}
	if recent[0].Ts == 0 {
		t.Fatal("事件应该带时间戳")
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
