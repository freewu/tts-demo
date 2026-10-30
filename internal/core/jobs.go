package core

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// 异步合成的任务状态。
//
// 为什么要有它：`POST /api/synthesize` 以前是同步的，长文本（十几分钟的推理）
// 会把 HTTP 请求一直挂在那儿——浏览器、反向代理、桌面壳的 http.Client 谁先到
// 超时谁就把连接掐了，用户看到的是「合成失败」，其实模型还在跑。
// 现在 POST 只负责排队并立刻返回 202 + job id，客户端轮询 `GET /api/synthesize/{id}`
// 拿状态，每个请求都是毫秒级，跑多久都不会超时。
const (
	JobQueued   = "queued"
	JobRunning  = "running"
	JobDone     = "done"
	JobFailed   = "failed"
	jobKeepLast = 20
)

// ErrJobNotFound 表示任务 id 不存在（或者已经被清掉了），对应 HTTP 404。
var ErrJobNotFound = errors.New("合成任务不存在（可能已经过期，重新发起一次）")

// SynthJob 是一次异步合成的状态快照。
type SynthJob struct {
	ID    string `json:"id"`
	Model string `json:"model"`
	// Text 是请求文本，列表里只给前 120 个字符够看了
	Text      string         `json:"text"`
	State     string         `json:"state"`
	CreatedAt uint64         `json:"created_at"`
	UpdatedAt uint64         `json:"updated_at"`
	ElapsedMS uint64         `json:"elapsed_ms"`
	Result    *SynthResponse `json:"result,omitempty"`
	Error     string         `json:"error,omitempty"`
}

// Done 报告任务是否已经有结论。
func (j SynthJob) Done() bool { return j.State == JobDone || j.State == JobFailed }

// jobStore 保存最近若干个任务；只有加锁的读写，不做调度。
type jobStore struct {
	mu    sync.Mutex
	order []string // 新 → 旧
	byID  map[string]*SynthJob
}

func newJobStore() *jobStore { return &jobStore{byID: map[string]*SynthJob{}} }

// add 登记一个新任务。
func (s *jobStore) add(j *SynthJob) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[j.ID] = j
	s.order = append([]string{j.ID}, s.order...)
	// 只留最近 jobKeepLast 个：长跑任务的结果本身在 history 里，不靠这个存档
	for len(s.order) > jobKeepLast {
		old := s.order[len(s.order)-1]
		s.order = s.order[:len(s.order)-1]
		delete(s.byID, old)
	}
}

// update 就地改一个任务（拷贝一份返回，避免调用方拿着指针改到运行时状态）。
func (s *jobStore) update(id string, fn func(j *SynthJob)) (SynthJob, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.byID[id]
	if !ok {
		return SynthJob{}, false
	}
	fn(j)
	if j.Done() {
		j.ElapsedMS = j.UpdatedAt - j.CreatedAt
	}
	return *j, true
}

// get 取一个任务快照。
func (s *jobStore) get(id string) (SynthJob, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.byID[id]
	if !ok {
		return SynthJob{}, false
	}
	out := *j
	if !out.Done() {
		out.ElapsedMS = nowMS() - out.CreatedAt
	}
	return out, true
}

// list 按「新 → 旧」返回最近的 limit 个任务。
func (s *jobStore) list(limit int) []SynthJob {
	s.mu.Lock()
	ids := append([]string{}, s.order...)
	out := make([]SynthJob, 0, len(ids))
	now := nowMS()
	for _, id := range ids {
		j, ok := s.byID[id]
		if !ok {
			continue
		}
		item := *j
		if !item.Done() {
			item.ElapsedMS = now - item.CreatedAt
		}
		out = append(out, item)
	}
	s.mu.Unlock()
	// order 已经是新增在前了，这里不排序也行；sort 只是给未来「按状态过滤」留的余地
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// EnqueueSynth 把合成请求排进后台，立刻返回任务快照。
//
// 参数错误（文本为空 / 模型不认识 / 不能克隆的模型给了 ref_audio）在这里就返回，
// 调用方还能给用户 400，而不是「排队成功了然后后台失败」。
func (c *Core) EnqueueSynth(req SynthRequest) (SynthJob, error) {
	spec, err := c.validateSynth(req)
	if err != nil {
		return SynthJob{}, err
	}

	job := &SynthJob{
		ID:        newJobID(),
		Model:     spec.ID,
		Text:      clipText(req.Text, 120),
		State:     JobQueued,
		CreatedAt: nowMS(),
		UpdatedAt: nowMS(),
	}
	c.jobs.add(job)
	out := *job

	c.Events.Info("core", fmt.Sprintf("合成任务 %s 已排队（%s，%d 字）", job.ID, spec.ID, len([]rune(req.Text))))

	run := c.synthesizer()
	go func() {
		c.jobs.update(job.ID, func(j *SynthJob) {
			j.State = JobRunning
			j.UpdatedAt = nowMS()
		})
		resp, err := run(req)
		c.jobs.update(job.ID, func(j *SynthJob) {
			j.UpdatedAt = nowMS()
			if err != nil {
				j.State = JobFailed
				j.Error = err.Error()
				return
			}
			j.State = JobDone
			j.Result = &resp
		})
		if err != nil {
			c.Events.Error("core", "合成任务 "+job.ID+" 失败："+err.Error())
			return
		}
		c.Events.Info("core", "合成任务 "+job.ID+" 完成")
	}()

	return out, nil
}

// synthesizer 返回真正跑「合成」的函数。
//
// 默认就是 c.Synthesize；测试通过 SetSynthRunner 把它换掉，
// 否则每排队一个任务就要真的起 python 进程、加载几 GB 权重。
func (c *Core) synthesizer() func(SynthRequest) (SynthResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.synthFn != nil {
		return c.synthFn
	}
	return c.Synthesize
}

// SetSynthRunner 替换异步任务的执行体，传 nil 恢复成真合成。只给测试用。
func (c *Core) SetSynthRunner(fn func(SynthRequest) (SynthResponse, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.synthFn = fn
}

// SynthJob 取一个任务的状态。
func (c *Core) SynthJob(id string) (SynthJob, error) {
	job, ok := c.jobs.get(strings.TrimSpace(id))
	if !ok {
		return SynthJob{}, ErrJobNotFound
	}
	return job, nil
}

// SynthJobs 列出最近的合成任务（新 → 旧）。
func (c *Core) SynthJobs(limit int) []SynthJob { return c.jobs.list(limit) }

// newJobID 给任务一个短 id：时间戳 + 4 字节随机，够用且能排序。
func newJobID() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("%x%s", time.Now().UnixNano()/1e6, hex.EncodeToString(buf))
}

// clipText 把长文本截短，用于任务列表展示。
func clipText(s string, max int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= max {
		return string(runes)
	}
	return string(runes[:max]) + "…"
}
