package core

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// waitJob 轮询任务到「有结论」，超时就失败。
func waitJob(t *testing.T, c *Core, id string) SynthJob {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err := c.SynthJob(id)
		if err != nil {
			t.Fatalf("SynthJob(%q): %v", id, err)
		}
		if job.Done() {
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("任务 %s 5 秒还没结论", id)
	return SynthJob{}
}

// fakeRunner 让异步任务走假合成，不真起 python。
func fakeRunner(calls *int, mu *sync.Mutex, resp SynthResponse, err error) func(SynthRequest) (SynthResponse, error) {
	return func(req SynthRequest) (SynthResponse, error) {
		mu.Lock()
		*calls++
		mu.Unlock()
		return resp, err
	}
}

// 参数错要在排队时就报出来：不能「排队成功了然后后台失败」，
// 那样前端只会拿到一个 202，用户看不到真正的原因。
func TestEnqueueSynthRejectsBadRequest(t *testing.T) {
	c := newCore(t)

	if _, err := c.EnqueueSynth(SynthRequest{Model: "kokoro-82m", Text: "  "}); err == nil {
		t.Fatal("空文本应该被拒绝")
	}
	if _, err := c.EnqueueSynth(SynthRequest{Model: "nope", Text: "你好"}); err == nil {
		t.Fatal("未知模型应该被拒绝")
	}
	if jobs := c.SynthJobs(10); len(jobs) != 0 {
		t.Fatalf("被拒绝的请求不该进任务列表，得到 %d 条", len(jobs))
	}
}

// 排队 → 后台跑完 → 结果写回任务；列表里也能查到。
func TestEnqueueSynthRunsInBackground(t *testing.T) {
	c := newCore(t)

	var (
		mu    sync.Mutex
		calls int
	)
	c.SetSynthRunner(fakeRunner(&calls, &mu, SynthResponse{
		Model:      "kokoro-82m",
		AudioPath:  "/tmp/out.wav",
		AudioURL:   "/audio/out.wav",
		SampleRate: 24000,
		Duration:   1234,
	}, nil))

	job, err := c.EnqueueSynth(SynthRequest{Model: "kokoro-82m", Text: "你好，世界"})
	if err != nil {
		t.Fatalf("EnqueueSynth: %v", err)
	}
	if job.ID == "" {
		t.Fatal("任务应该有 id")
	}
	if job.State != JobQueued && job.State != JobRunning {
		t.Fatalf("刚排队的任务状态 = %q", job.State)
	}
	if !strings.Contains(job.Text, "你好") {
		t.Fatalf("任务里应该带上文本摘要，得到 %q", job.Text)
	}

	done := waitJob(t, c, job.ID)
	if done.State != JobDone {
		t.Fatalf("状态 = %q，error = %q", done.State, done.Error)
	}
	if done.Result == nil || done.Result.AudioPath != "/tmp/out.wav" {
		t.Fatalf("结果没写回任务：%+v", done.Result)
	}
	if done.ElapsedMS == 0 && done.CreatedAt > 0 && done.UpdatedAt > done.CreatedAt {
		t.Fatalf("跑完的任务应该有耗时：%d", done.ElapsedMS)
	}

	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 1 {
		t.Fatalf("合成执行了 %d 次，应该只跑 1 次", got)
	}

	list := c.SynthJobs(10)
	if len(list) != 1 || list[0].ID != job.ID {
		t.Fatalf("任务列表应该有刚跑完的那个，得到 %+v", list)
	}
}

// 后台失败 → 任务的 error 文本要能直接给用户看。
func TestEnqueueSynthRecordsFailure(t *testing.T) {
	c := newCore(t)

	var (
		mu    sync.Mutex
		calls int
	)
	c.SetSynthRunner(fakeRunner(&calls, &mu, SynthResponse{}, errors.New("显存不够")))

	job, err := c.EnqueueSynth(SynthRequest{Model: "kokoro-82m", Text: "你好"})
	if err != nil {
		t.Fatalf("EnqueueSynth: %v", err)
	}
	done := waitJob(t, c, job.ID)
	if done.State != JobFailed {
		t.Fatalf("状态 = %q，应该 failed", done.State)
	}
	if !strings.Contains(done.Error, "显存不够") {
		t.Fatalf("失败原因应该写进任务：%q", done.Error)
	}
	if done.Result != nil {
		t.Fatal("失败的任务不该带结果")
	}
}

// 任务 id 不存在 → ErrJobNotFound（API 映射成 404）。
func TestSynthJobNotFound(t *testing.T) {
	c := newCore(t)
	if _, err := c.SynthJob("nope"); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("err = %v，想要 ErrJobNotFound", err)
	}
	if _, err := c.SynthJob("  "); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("空 id 也该是 ErrJobNotFound，得到 %v", err)
	}
}

// 只留最近 jobKeepLast 个：长跑任务的结果本身在 history 里，不靠这个存档。
func TestJobStoreKeepsOnlyRecent(t *testing.T) {
	s := newJobStore()
	first := ""
	for i := 0; i < jobKeepLast+5; i++ {
		job := &SynthJob{ID: newJobID() + string(rune('a'+i)), State: JobQueued}
		if i == 0 {
			first = job.ID
		}
		s.add(job)
		time.Sleep(time.Millisecond) // 让 CreatedAt 单调，列表排序才确定
	}
	if _, ok := s.get(first); ok {
		t.Fatal("最老的任务应该被丢掉")
	}
	if got := len(s.list(0)); got != jobKeepLast {
		t.Fatalf("列表长度 = %d，想要 %d", got, jobKeepLast)
	}
	// 新的排前面
	list := s.list(jobKeepLast)
	if len(list) != jobKeepLast {
		t.Fatalf("list(limit) = %d 条", len(list))
	}
	for i := 1; i < len(list); i++ {
		if list[i-1].CreatedAt < list[i].CreatedAt {
			t.Fatal("列表应该新 → 旧")
		}
	}
}

// clipText 给任务列表做摘要：超长截断并加省略号，且按字符（不是字节）算。
func TestClipText(t *testing.T) {
	if got := clipText("  你好  ", 10); got != "你好" {
		t.Fatalf("clipText = %q", got)
	}
	long := strings.Repeat("字", 130)
	got := clipText(long, 120)
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("超长应该加省略号：%q", got)
	}
	if n := len([]rune(strings.TrimSuffix(got, "…"))); n != 120 {
		t.Fatalf("截断后应该是 120 个字，得到 %d", n)
	}
}

// 同一个模型的合成必须串行：worker 是单进程顺序读请求的，
// 并发进去只会互相堵住，还可能在「没就绪」时各起一个进程。
func TestSynthLockIsPerModel(t *testing.T) {
	c := newCore(t)

	a1 := c.synthLock("kokoro-82m")
	a2 := c.synthLock("kokoro-82m")
	b := c.synthLock("chattts")
	if a1 != a2 {
		t.Fatal("同一个模型应该复用同一把锁")
	}
	if a1 == b {
		t.Fatal("不同模型应该是不同的锁")
	}

	// 锁住了别人就拿不到：证明它真的是互斥量
	a1.Lock()
	got := make(chan struct{})
	go func() {
		a2.Lock()
		a2.Unlock()
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("同模型的第二把锁不该在第一次 Lock 期间拿到")
	case <-time.After(50 * time.Millisecond):
	}
	a1.Unlock()
	select {
	case <-got:
	case <-time.After(time.Second):
		t.Fatal("第一次 Unlock 之后应该能拿到")
	}
}
