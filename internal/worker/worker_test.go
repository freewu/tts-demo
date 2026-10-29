package worker

import (
	"encoding/json"
	"testing"
)

func TestParseProgressBytesFull(t *testing.T) {
	got := ParseProgressBytes(map[string]any{
		"bytes":            float64(1288490188),
		"total_bytes":      json.Number("3006477107"),
		"files_done":       float64(3),
		"files_total":      float64(7),
		"file":             "model-00001-of-00002.safetensors",
		"file_bytes":       float64(536870912),
		"file_total_bytes": float64(1073741824),
	})
	if got == nil {
		t.Fatal("有字节数时不该返回 nil")
	}
	if got.Done != 1288490188 || got.Total != 3006477107 {
		t.Fatalf("字节数解析不对：%+v", got)
	}
	if got.FilesDone != 3 || got.FilesTotal != 7 {
		t.Fatalf("文件数解析不对：%+v", got)
	}
	if got.File == nil || *got.File != "model-00001-of-00002.safetensors" {
		t.Fatalf("文件名解析不对：%+v", got.File)
	}
	if got.FileDone != 536870912 || got.FileTotal != 1073741824 {
		t.Fatalf("单文件进度解析不对：%+v", got)
	}
}

func TestParseProgressBytesRequiresByteFields(t *testing.T) {
	if got := ParseProgressBytes(map[string]any{"file": "a.bin"}); got != nil {
		t.Fatalf("没有 bytes / total_bytes 时应返回 nil：%+v", got)
	}
	if got := ParseProgressBytes(map[string]any{"bytes": float64(1)}); got == nil || got.Total != 0 {
		t.Fatalf("只有 bytes 也算有进度：%+v", got)
	}
}

func TestParseProgressBytesIgnoresBadValues(t *testing.T) {
	got := ParseProgressBytes(map[string]any{
		"bytes":       float64(-1),
		"total_bytes": "很多",
		"file":        "",
	})
	if got != nil {
		t.Fatalf("非法数值应被忽略：%+v", got)
	}

	got = ParseProgressBytes(map[string]any{
		"bytes": float64(10),
		"file":  "",
	})
	if got == nil || got.File != nil {
		t.Fatalf("空文件名应留 nil（前端据此不显示单文件行）：%+v", got)
	}
}

func TestStringifyID(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{"7", "7"},
		{float64(7), "7"},
		{json.Number("7"), "7"},
		{nil, ""},
		{true, ""},
	}
	for _, tc := range cases {
		if got := stringifyID(tc.in); got != tc.want {
			t.Errorf("stringifyID(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStringListAndNumber(t *testing.T) {
	list := stringList([]any{"sine", 1, "formant"})
	if len(list) != 2 || list[0] != "sine" || list[1] != "formant" {
		t.Fatalf("stringList = %v", list)
	}
	if got := stringList("sine"); got != nil {
		t.Fatalf("非数组应返回 nil：%v", got)
	}
	if got := number(float64(1.5)); got == nil || *got != 1.5 {
		t.Fatalf("number = %v", got)
	}
	if got := number(json.Number("2")); got == nil || *got != 2 {
		t.Fatalf("number(json.Number) = %v", got)
	}
	if got := number("2"); got != nil {
		t.Fatalf("字符串不该被当成数字：%v", got)
	}
}

func TestCloneMapIsShallowCopy(t *testing.T) {
	src := map[string]any{"cmd": "synthesize"}
	out := cloneMap(src)
	out["cmd"] = "load"
	if src["cmd"] != "synthesize" {
		t.Fatal("cloneMap 应该是副本，不该改到原 map")
	}
}
