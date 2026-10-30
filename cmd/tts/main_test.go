package main

import (
	"strings"
	"testing"

	"github.com/bluefrog/tts-manager/internal/core"
)

func TestSplitValueFlagsMixesTextAndFlags(t *testing.T) {
	valued := []string{"model", "voice", "speed", "o", "out"}
	cases := []struct {
		name    string
		args    []string
		flags   []string
		textPos []string
	}{
		{
			name:    "flag 在前",
			args:    []string{"--model", "kokoro-82m", "--voice", "zf_xiaoxiao", "你好"},
			flags:   []string{"--model", "kokoro-82m", "--voice", "zf_xiaoxiao"},
			textPos: []string{"你好"},
		},
		{
			name:    "flag 在后（just say 的写法）",
			args:    []string{"你好", "世界", "--model", "kokoro-82m", "-o", "out.wav"},
			flags:   []string{"--model", "kokoro-82m", "-o", "out.wav"},
			textPos: []string{"你好", "世界"},
		},
		{
			name:    "等号写法不吃下一个参数",
			args:    []string{"--model=kokoro-82m", "你好"},
			flags:   []string{"--model=kokoro-82m"},
			textPos: []string{"你好"},
		},
		{
			name:    "无 flag",
			args:    []string{"你好"},
			flags:   nil,
			textPos: []string{"你好"},
		},
		{
			name:    "负号不当 flag（语速写成 -0.5 之外的情况）",
			args:    []string{"-"},
			flags:   nil,
			textPos: []string{"-"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			flags, positional := splitValueFlags(tc.args, valued)
			if strings.Join(flags, " ") != strings.Join(tc.flags, " ") {
				t.Fatalf("flags = %v, want %v", flags, tc.flags)
			}
			if strings.Join(positional, " ") != strings.Join(tc.textPos, " ") {
				t.Fatalf("positional = %v, want %v", positional, tc.textPos)
			}
		})
	}
}

func TestWeightsCell(t *testing.T) {
	percent := func(p float64) *float64 { return &p }
	cases := []struct {
		name   string
		repo   string
		status core.WeightsStatus
		want   string
	}{
		{"没有仓库就是无需权重", "", core.WeightsStatus{State: "ready"}, "无需权重"},
		{"有仓库但体积未知", "org/model", core.WeightsStatus{State: "ready"}, "就绪"},
		{"就绪带体积", "org/model", core.WeightsStatus{State: "ready", DownloadedBytes: 1024}, "就绪 1.0 KiB"},
		{"未下载", "org/model", core.WeightsStatus{State: "missing"}, "未下载"},
		{
			name:   "下载中",
			repo:   "org/model",
			status: core.WeightsStatus{State: "missing", DownloadedBytes: 512 << 20, TotalBytes: 1 << 30, Percent: percent(50)},
			want:   "512.0 MiB / 1.0 GiB (50%)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := weightsCell(tc.repo, tc.status); got != tc.want {
				t.Fatalf("weightsCell = %q, want %q", got, tc.want)
			}
		})
	}
}
