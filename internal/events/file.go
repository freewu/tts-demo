package events

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// FileSink 把事件按天写进 `<dir>/yyyy-mm-dd.log`。
//
// 每行和日志页看到的一样：`2026-10-30 00:41:39  info  core  数据目录：...`。
// 文件按事件自己的时间戳分天（跨天自动换文件），一行一次 write，
// 不缓冲：进程被 kill 也只会丢掉最后没写的那条。
type FileSink struct {
	dir string

	mu   sync.Mutex
	day  string
	file *os.File
	// last 记每个 (source, stage) 上一次写的进度内容：一模一样的不重复写，
	// 免得下载时一天几千行「42% / 43%」把真日志淹了。
	last map[string]string
}

// NewFileSink 建一个写进 dir 的落地器（目录不存在会被创建）。
func NewFileSink(dir string) (*FileSink, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建日志目录失败: %s: %w", dir, err)
	}
	return &FileSink{dir: dir, last: map[string]string{}}, nil
}

// Dir 是落地器写哪个目录。
func (s *FileSink) Dir() string { return s.dir }

// File 返回 at 这一天的文件路径。
func (s *FileSink) File(at time.Time) string {
	return filepath.Join(s.dir, at.Format("2006-01-02")+".log")
}

// Write 写一条事件（EventBus 的 Sink）。
func (s *FileSink) Write(ev Event) {
	text, ok := Line(ev)
	if !ok {
		return
	}
	at := time.UnixMilli(ev.Ts)
	if ev.Ts <= 0 {
		at = time.Now()
	}

	key := ""
	if ev.Type == TypeProgress {
		key = ev.Source + "\x00" + ev.Stage
		s.mu.Lock()
		prev, seen := s.last[key]
		if seen && prev == text {
			s.mu.Unlock()
			return
		}
		s.last[key] = text
		s.mu.Unlock()
	}
	s.append(at, text)
}

// append 把一行落到 at 那天的文件里（必要时换文件）。
func (s *FileSink) append(at time.Time, text string) {
	day := at.Format("2006-01-02")

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil || s.day != day {
		if s.file != nil {
			_ = s.file.Close()
			s.file, s.day = nil, ""
		}
		file, err := os.OpenFile(s.File(at), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		s.file, s.day = file, day
	}
	_, _ = s.file.WriteString(at.Format("2006-01-02 15:04:05") + "  " + text + "\n")
}

// Close 关掉当前文件（进程退出时用得上；不调也不会丢已写的行）。
func (s *FileSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file, s.day = nil, ""
	return err
}

// Line 把一条事件写成一行的样子：级别、来源、内容三列，和日志页同款。
// ok 为 false 表示这类事件不落地（目前没有）。
func Line(ev Event) (text string, ok bool) {
	level, source, message, ok := describe(ev)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%-9s %-16s %s", level, source, message), true
}

// describe 把四类事件摊平成「级别 / 来源 / 内容」三列。
func describe(ev Event) (level, source, message string, ok bool) {
	switch ev.Type {
	case TypeLog:
		return ev.Level, ev.Source, deref(ev.Message), true
	case TypeProgress:
		source := ev.Source
		if ev.Stage != "" {
			source += "/" + ev.Stage
		}
		message := deref(ev.Message)
		if ev.Percent != nil {
			message = fmt.Sprintf("%.0f%% %s", *ev.Percent, message)
		}
		return "progress", source, message, true
	case TypeStatus:
		message = ev.State
		if ev.Message != nil && *ev.Message != "" {
			message += " · " + *ev.Message
		}
		return "status", ev.Model, message, true
	case TypeEnv:
		message = ev.State
		if ev.Message != nil && *ev.Message != "" {
			message += " · " + *ev.Message
		}
		return "env", "python", message, true
	}
	return "", "", "", false
}

// deref 读可空字符串。
func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
