package hub

import (
	"net/http"
	"testing"
)

func TestResolveCandidates(t *testing.T) {
	if got := ResolveCandidates(""); len(got) != 2 || got[0] != DefaultEndpoint || got[1] != MirrorEndpoint {
		t.Fatalf("没有显式端点时应「官方 → 镜像」：%v", got)
	}
	if got := ResolveCandidates(" https://hf-mirror.com/ "); len(got) != 1 || got[0] != "https://hf-mirror.com" {
		t.Fatalf("显式端点应去空格去尾斜杠且唯一：%v", got)
	}
}

func TestRetryable(t *testing.T) {
	cases := map[int]bool{
		200:                     false,
		204:                     false,
		301:                     true,
		429:                     true,
		500:                     true,
		503:                     true,
		http.StatusUnauthorized: false,
		http.StatusForbidden:    false,
		http.StatusNotFound:     false,
	}
	for status, want := range cases {
		if got := Retryable(status); got != want {
			t.Errorf("Retryable(%d) = %v, want %v", status, got, want)
		}
	}
}

func TestParseRepoInfo(t *testing.T) {
	body := map[string]any{
		"pipeline_tag": "text-to-speech",
		"library_name": "transformers",
		"tags":         []any{"tts", "audio"},
		"lastModified": "2024-10-01T00:00:00.000Z",
		"downloads":    float64(1234),
		"likes":        float64(7),
		"gated":        "manual",
		"private":      true,
		"siblings": []any{
			map[string]any{"rfilename": "config.json", "size": float64(100)},
			map[string]any{"rfilename": "model.safetensors", "size": float64(900)},
			map[string]any{"path": "tokenizer.json"},
			map[string]any{"size": float64(5)},
		},
	}

	info := Parse("owner/repo", DefaultEndpoint, body)
	if !info.Exists || !info.Reachable {
		t.Fatalf("解析成功应标记可达：%+v", info)
	}
	if info.TotalBytes != 1000 {
		t.Fatalf("总体积 = %d, want 1000", info.TotalBytes)
	}
	if len(info.Files) != 3 {
		t.Fatalf("没有文件名的条目应被跳过：%+v", info.Files)
	}
	if info.Files[2].Name != "tokenizer.json" || info.Files[2].Bytes != nil {
		t.Fatalf("`path` 也该认，缺 size 时为 nil：%+v", info.Files[2])
	}
	if !info.Gated || !info.Private {
		t.Fatalf("gated / private 解析不对：%+v", info)
	}
	if info.PipelineTag == nil || *info.PipelineTag != "text-to-speech" {
		t.Fatalf("pipeline_tag 丢了：%+v", info.PipelineTag)
	}
	if info.Downloads != 1234 || info.Likes != 7 {
		t.Fatalf("下载量/点赞数不对：%+v", info)
	}
}

func TestParseGatedFalseIsNotGated(t *testing.T) {
	info := Parse("owner/repo", DefaultEndpoint, map[string]any{"gated": false})
	if info.Gated {
		t.Fatal("gated=false 不该算受限")
	}
}

func TestStructureHint(t *testing.T) {
	cases := []struct {
		files   []string
		library string
		want    string
	}{
		{files: []string{"model.gguf"}, want: "GGUF 权重"},
		{files: []string{"encoder.onnx"}, want: "ONNX 权重"},
		{files: []string{"config.json", "modeling_x.py"}, want: "transformers 权重"},
		{files: []string{"model.safetensors"}, want: "PyTorch 权重"},
		{files: []string{"pytorch_model.bin"}, want: "PyTorch 权重"},
		{files: []string{"README.md"}, want: "未知结构"},
		{files: nil, want: "未知结构"},
		// coqui/XTTS-v2 官方发布版：也有 config.json，但不是 transformers 权重
		{
			files: []string{"config.json", "model.pth", "vocab.json", "speakers_xtts.pth", "dvae.pth", "mel_stats.pth"},
			want:  "Coqui TTS 权重（model.pth）",
		},
		// HuggingFace API 直接说 library_name=coqui 时不用猜
		{
			files:   []string{"config.json", "model.pth"},
			library: "coqui",
			want:    "Coqui TTS 权重（model.pth）",
		},
		// 带 safetensors 的仓库基本不是 coqui，别抢 transformers 的判断
		{files: []string{"config.json", "model.pth", "model.safetensors"}, want: "transformers 权重"},
	}
	for _, tc := range cases {
		info := &RepoInfo{}
		if tc.library != "" {
			lib := tc.library
			info.LibraryName = &lib
		}
		for _, name := range tc.files {
			info.Files = append(info.Files, RepoFile{Name: name})
		}
		if got := info.StructureHint(); got != tc.want {
			t.Errorf("StructureHint(%v, library=%q) = %q, want %q", tc.files, tc.library, got, tc.want)
		}
	}
}

func TestFailureShape(t *testing.T) {
	info := Failure("owner/repo", DefaultEndpoint, "网络错误")
	if info.Error == nil || *info.Error != "网络错误" {
		t.Fatalf("失败结论应带原因：%+v", info)
	}
	if info.Exists || info.Reachable {
		t.Fatal("失败结论不该标记可达")
	}
	// 前端直接遍历这两个字段，不能是 nil
	if info.Tags == nil || info.Files == nil {
		t.Fatalf("切片字段不能是 nil：%+v", info)
	}
}

func TestProbeFallsBackToMirror(t *testing.T) {
	client := WithCandidates([]string{DefaultEndpoint, MirrorEndpoint})
	var tried []string
	info := client.Probe("owner/repo", func(repo, endpoint string) probe {
		tried = append(tried, endpoint)
		if endpoint == DefaultEndpoint {
			return probe{kind: probeRetry, info: Failure(repo, endpoint, "网络错误")}
		}
		return probe{kind: probeFinal, info: Parse(repo, endpoint, map[string]any{"tags": []any{"tts"}})}
	})

	if len(tried) != 2 || tried[0] != DefaultEndpoint || tried[1] != MirrorEndpoint {
		t.Fatalf("应该先官方后镜像：%v", tried)
	}
	if !info.Exists || info.Endpoint != MirrorEndpoint {
		t.Fatalf("应该采用镜像的结论：%+v", info)
	}
	if client.Endpoint() != MirrorEndpoint {
		t.Fatalf("通了的端点应被记住：%s", client.Endpoint())
	}
}

func TestProbeStopsWhenNoFallback(t *testing.T) {
	client := WithCandidates([]string{DefaultEndpoint})
	calls := 0
	info := client.Probe("owner/repo", func(repo, endpoint string) probe {
		calls++
		return probe{kind: probeRetry, info: Failure(repo, endpoint, "网络错误")}
	})
	if calls != 1 {
		t.Fatalf("只有一个候选不该重试：%d 次", calls)
	}
	if info.Error == nil {
		t.Fatalf("全失败时也要返回最后一次结论：%+v", info)
	}
}

func TestProbeWithoutCandidates(t *testing.T) {
	client := WithCandidates(nil)
	if info := client.Probe("owner/repo", func(repo, endpoint string) probe {
		t.Fatal("没有候选时不该发起请求")
		return probe{}
	}); info == nil || info.Error == nil {
		t.Fatalf("应该返回失败结论：%+v", info)
	}
}
