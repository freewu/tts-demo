package core

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bluefrog/tts-manager/internal/events"
	"github.com/bluefrog/tts-manager/internal/gpu"
	"github.com/bluefrog/tts-manager/internal/models"
)

func newCore(t *testing.T) *Core {
	t.Helper()
	// 预热探测会打网络，测试里一律关掉
	t.Setenv("TTS_NO_PREWARM", "1")
	t.Setenv("HF_ENDPOINT", "https://hf-mirror.example")

	root := t.TempDir()
	c, err := InitWith(&root)
	if err != nil {
		t.Fatalf("InitWith: %v", err)
	}
	return c
}

func TestHumanBytes(t *testing.T) {
	cases := map[uint64]string{
		0:                      "0 B",
		512:                    "512 B",
		1024:                   "1.0 KiB",
		1536:                   "1.5 KiB",
		1024 * 1024:            "1.0 MiB",
		3 * 1024 * 1024 * 1024: "3.0 GiB",
	}
	for bytes, want := range cases {
		if got := HumanBytes(bytes); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", bytes, got, want)
		}
	}
}

func TestInitWritesDailyLogFile(t *testing.T) {
	c := newCore(t)

	path := filepath.Join(c.Paths.LogsDir(), time.Now().Format("2006-01-02")+".log")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("logs/<日期>.log 应该被创建：%v", err)
	}
	text := string(raw)
	if !strings.Contains(text, "数据目录：") {
		t.Fatalf("日志文件里应该有启动那几条：\n%s", text)
	}
	if !strings.Contains(text, "日志文件：") {
		t.Fatalf("日志文件里应该指出自己写在哪：\n%s", text)
	}
}

func TestInitCreatesUserCatalogAndSources(t *testing.T) {
	c := newCore(t)

	if _, err := os.Stat(c.Paths.ConfigFile()); err != nil {
		t.Fatalf("首次启动应把内置清单写到用户目录：%v", err)
	}
	if len(c.Catalog.All()) == 0 {
		t.Fatal("清单为空")
	}
	if _, err := c.Spec("your-tts"); err != nil {
		t.Fatalf("your-tts 应该在清单里：%v", err)
	}
	if _, err := c.Spec("不存在的模型"); err == nil {
		t.Fatal("未知模型应该报错")
	}
}

func TestWeightsStatusWithoutRepoIsReady(t *testing.T) {
	c := newCore(t)
	spec, err := c.Spec("your-tts")
	if err != nil {
		t.Fatalf("Spec: %v", err)
	}

	status := c.WeightsStatus(spec, nil, 0)
	if !status.Ready() {
		t.Fatalf("没有 HF 仓库的模型应直接算就绪：%+v", status)
	}
	if status.Message == nil || *status.Message != "无需下载权重" {
		t.Fatalf("文案不对：%+v", status.Message)
	}
}

func TestWeightsStatusMissingThenReady(t *testing.T) {
	c := newCore(t)
	spec, err := c.Spec("breeze-tts-2")
	if err != nil {
		t.Fatalf("Spec: %v", err)
	}

	status := c.WeightsStatus(spec, nil, 3*1024*1024*1024)
	if status.State != "missing" {
		t.Fatalf("没下过应显示 missing：%+v", status)
	}
	if status.TotalBytes != 3*1024*1024*1024 {
		t.Fatalf("应采信 Hub 报的体积：%+v", status)
	}

	// 只有标记、没有缓存目录 —— 仍然不算就绪（会被误判过，这里守住）
	c.writeMarker(spec, 1234, 2)
	if got := c.WeightsStatus(spec, nil, 0); got.Ready() {
		t.Fatalf("缓存目录不存在时标记应失效：%+v", got)
	}

	// 缓存目录 + 标记 → 就绪
	cache := filepath.Join(c.Paths.HFHome(), spec.RepoCacheDir())
	if err := os.MkdirAll(filepath.Join(cache, "blobs"), 0o755); err != nil {
		t.Fatalf("建缓存目录: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(cache, "snapshots", "rev"), 0o755); err != nil {
		t.Fatalf("建快照目录: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cache, "blobs", "deadbeef"), make([]byte, 4096), 0o644); err != nil {
		t.Fatalf("写权重: %v", err)
	}
	got := c.WeightsStatus(spec, nil, 0)
	if !got.Ready() {
		t.Fatalf("标记 + 缓存都在时应就绪：%+v", got)
	}
	if got.DownloadedBytes < 4096 {
		t.Fatalf("已下载字节应至少等于磁盘实际：%+v", got)
	}
}

func TestWeightsStatusDownloadingUsesLiveProgress(t *testing.T) {
	c := newCore(t)
	spec, err := c.Spec("breeze-tts-2")
	if err != nil {
		t.Fatalf("Spec: %v", err)
	}

	file := "model-00001-of-00002.safetensors"
	live := &ProgressState{
		Stage:   "download",
		Message: strPtr("下载中"),
		Bytes: &events.ProgressBytes{
			Done:       512,
			Total:      1024,
			FilesDone:  1,
			FilesTotal: 2,
			File:       &file,
			FileDone:   256,
			FileTotal:  512,
		},
	}

	status := c.WeightsStatus(spec, live, 0)
	if status.State != "downloading" {
		t.Fatalf("有实时进度应显示 downloading：%+v", status)
	}
	if status.Percent == nil || *status.Percent != 50 {
		t.Fatalf("百分比应采信实时进度：%+v", status.Percent)
	}
	if status.TotalBytes != 1024 {
		t.Fatalf("总体积应采信实时进度：%+v", status)
	}
	if status.File == nil || *status.File != file || status.FileBytes != 256 {
		t.Fatalf("单文件进度没透传：%+v", status)
	}
	if status.FilesDone != 1 || status.FilesTotal != 2 {
		t.Fatalf("文件数没透传：%+v", status)
	}
}

func TestWeightsStatusPercentCappedAt100(t *testing.T) {
	c := newCore(t)
	spec, err := c.Spec("breeze-tts-2")
	if err != nil {
		t.Fatalf("Spec: %v", err)
	}
	live := &ProgressState{Stage: "download", Bytes: &events.ProgressBytes{Done: 2048, Total: 1024}}
	status := c.WeightsStatus(spec, live, 0)
	if status.Percent == nil || *status.Percent != 100 {
		t.Fatalf("百分比不该超过 100：%+v", status.Percent)
	}
}

func TestWeightsCachedOnlyWithMarker(t *testing.T) {
	c := newCore(t)
	spec, err := c.Spec("breeze-tts-2")
	if err != nil {
		t.Fatalf("Spec: %v", err)
	}
	if c.WeightsCached(spec) {
		t.Fatal("什么都没下时不该算缓存好了")
	}
}

func TestDescribeHandlesStates(t *testing.T) {
	percent := 42.0
	msg := "已下 3/12 个文件"
	cases := []struct {
		status WeightsStatus
		want   string
	}{
		{WeightsStatus{State: "missing"}, "权重尚未下载"},
		{WeightsStatus{State: "ready"}, "权重已就绪"},
		{WeightsStatus{State: "missing", TotalBytes: 2048}, "权重尚未下载（约 2.0 KiB）"},
		{WeightsStatus{State: "ready", DownloadedBytes: 1024}, "权重已就绪（1.0 KiB）"},
		{
			WeightsStatus{
				State:           "downloading",
				DownloadedBytes: 1024,
				TotalBytes:      4096,
				Percent:         &percent,
				Message:         &msg,
			},
			"已下载 1.0 KiB / 4.0 KiB（42%），已下 3/12 个文件",
		},
		{WeightsStatus{State: "partial", DownloadedBytes: 1024}, "已下载 1.0 KiB"},
	}
	for _, tc := range cases {
		if got := tc.status.Describe(); got != tc.want {
			t.Errorf("Describe() = %q, want %q", got, tc.want)
		}
	}
}

func TestUpdateLayout(t *testing.T) {
	c := newCore(t)
	modelsDir := t.TempDir()
	outDir := t.TempDir()

	layout, err := c.UpdateLayout(&modelsDir, &outDir)
	if err != nil {
		t.Fatalf("UpdateLayout: %v", err)
	}
	if layout.ModelsDir == nil || *layout.ModelsDir != modelsDir {
		t.Fatalf("权重目录没更新：%+v", layout)
	}
	if c.Paths.OutDir() != outDir {
		t.Fatalf("产物目录没生效：%s", c.Paths.OutDir())
	}

	// nil = 不改；空串 = 恢复默认
	blank := ""
	layout, err = c.UpdateLayout(nil, &blank)
	if err != nil {
		t.Fatalf("UpdateLayout: %v", err)
	}
	if layout.ModelsDir == nil || *layout.ModelsDir != modelsDir {
		t.Fatalf("nil 不该改动权重目录：%+v", layout)
	}
	if layout.OutDir != nil || c.Paths.OutDir() != c.Paths.DefaultOutDir() {
		t.Fatalf("空串应恢复默认产物目录：%+v", layout)
	}

	relative := "weights"
	if _, err := c.UpdateLayout(&relative, nil); err == nil {
		t.Fatal("相对路径应该被拒绝")
	}
}

func TestModelsListIsStableAndComplete(t *testing.T) {
	c := newCore(t)
	list := c.Models(false)
	// 清单里的条目按顺序出现在列表里
	want := make([]string, 0, len(c.Catalog.All()))
	for _, spec := range c.Catalog.All() {
		if !spec.Hidden {
			want = append(want, spec.ID)
		}
	}
	if len(list) != len(want) {
		t.Fatalf("列表条数 = %d，清单 %d", len(list), len(want))
	}
	for idx, info := range list {
		if info.ID != want[idx] {
			t.Fatalf("顺序不一致：%s != %s", info.ID, want[idx])
		}
		if info.Weights.State == "" {
			t.Fatalf("%s 没算权重状态", info.ID)
		}
	}
	if ids := c.ActiveModels(); len(ids) != 0 {
		t.Fatalf("刚启动不该有启用中的模型：%v", ids)
	}
	if c.ActiveModel() != nil {
		t.Fatal("刚启动不该有「当前模型」")
	}
}

// TestHiddenModelStaysOutOfList 是 `hidden = true` 的契约：
// 不进模型列表，但按 id 仍然调得到（自测 / 占位模型的调试路径靠它）。
func TestHiddenModelStaysOutOfList(t *testing.T) {
	t.Setenv("TTS_NO_PREWARM", "1")
	t.Setenv("HF_ENDPOINT", "https://hf-mirror.example")
	extra := filepath.Join(t.TempDir(), "models.toml")
	raw := `
[[models]]
id = "stub"
name = "占位模型"
engine = "edge"
repo = ""
hidden = true
description = "只用来验证 hidden 契约"
`
	if err := os.WriteFile(extra, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TTS_MODELS_FILE", extra)

	root := t.TempDir()
	c, err := InitWith(&root)
	if err != nil {
		t.Fatalf("InitWith: %v", err)
	}
	for _, info := range c.Models(false) {
		if info.ID == "stub" {
			t.Fatal("hidden 的模型不该出现在列表里")
		}
	}
	if _, err := c.Spec("stub"); err != nil {
		t.Fatalf("hidden 的模型应该还能按 id 调：%v", err)
	}
}

func TestInfoCarriesPathsAndEndpoint(t *testing.T) {
	c := newCore(t)
	info := c.Info()
	if info["version"] == nil || info["catalogSources"] == nil || info["paths"] == nil {
		t.Fatalf("Info 字段缺失：%+v", info)
	}
	if endpoint, _ := info["hfEndpoint"].(string); endpoint != "https://hf-mirror.example" {
		t.Fatalf("HF_ENDPOINT 没生效：%v", info["hfEndpoint"])
	}
	describe, ok := info["paths"].(map[string]string)
	if !ok || describe["root"] != c.Paths.Root {
		t.Fatalf("paths 不对：%+v", info["paths"])
	}
}

func TestLocalDirOptionSkipsDownload(t *testing.T) {
	c := newCore(t)
	custom := t.TempDir()
	spec := models.ModelSpec{
		ID:      "local",
		Name:    "Local",
		Engine:  "hf-transformers",
		Repo:    "owner/repo",
		Options: map[string]any{"local_dir": custom},
	}
	status := c.WeightsStatus(spec, nil, 0)
	if !status.Ready() {
		t.Fatalf("指定 local_dir 时应直接就绪：%+v", status)
	}
	if status.Message == nil || *status.Message != "使用本地权重目录 "+custom {
		t.Fatalf("文案不对：%+v", status.Message)
	}
}

func strPtr(value string) *string { return &value }

// blockedByGPU 只在「确定没有 CUDA」时挡；探测不确定就放行，别误报。
func TestBlockedByGPU(t *testing.T) {
	gpuModel := models.ModelSpec{ID: "breeze", RequiresGPU: true}
	cpuModel := models.ModelSpec{ID: "kokoro"}

	cases := []struct {
		name    string
		spec    models.ModelSpec
		info    gpu.Info
		blocked bool
	}{
		{"没显卡的 GPU 模型要挡", gpuModel, gpu.Info{Known: true, Available: false, Reason: "没有 NVIDIA 显卡"}, true},
		{"有显卡就放行", gpuModel, gpu.Info{Known: true, Available: true}, false},
		{"探测不确定时放行", gpuModel, gpu.Info{Known: false}, false},
		{"CPU 模型永远放行", cpuModel, gpu.Info{Known: true, Available: false}, false},
	}
	for _, c := range cases {
		blocked, why := blockedByGPU(c.spec, c.info)
		if blocked != c.blocked {
			t.Errorf("%s: blocked = %v，想要 %v", c.name, blocked, c.blocked)
		}
		if blocked && !strings.Contains(why, "kokoro") {
			t.Errorf("%s: 拒绝原因里要给出能跑的替代模型，实际 %q", c.name, why)
		}
	}
}

func TestSynthExtraRejectsTextWithoutAudio(t *testing.T) {
	c := newCore(t)
	_, err := c.synthExtra(models.ModelSpec{ID: "xtts", Clone: true}, SynthRequest{RefText: "你好"})
	if err == nil || !strings.Contains(err.Error(), "参考音频") {
		t.Fatalf("只有参考文本应该报错，实际 %v", err)
	}
}

func TestSynthExtraRejectsNonCloneModel(t *testing.T) {
	c := newCore(t)
	spec := models.ModelSpec{ID: "kokoro", Name: "Kokoro-82M"}
	_, err := c.synthExtra(spec, SynthRequest{RefAudio: "clone-abc.wav"})
	if err == nil {
		t.Fatal("不能克隆的模型应该报错")
	}
	if !strings.Contains(err.Error(), "xtts-v2") {
		t.Fatalf("报错里应该给出能克隆的模型，实际 %v", err)
	}
}

func TestSynthExtraResolvesStoredVoice(t *testing.T) {
	c := newCore(t)
	if c.Voices == nil {
		t.Fatal("Core 应该带一个参考音频库")
	}
	saved, err := c.SaveVoice("ref.wav", bytes.NewReader(testWAV(1)))
	if err != nil {
		t.Fatalf("SaveVoice: %v", err)
	}
	raw, err := c.synthExtra(models.ModelSpec{ID: "xtts", Clone: true}, SynthRequest{
		RefAudio: saved.ID,
		RefText:  "  参考文本  ",
	})
	if err != nil {
		t.Fatalf("synthExtra: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("extra 应该是合法 JSON: %v", err)
	}
	path, _ := payload["ref_audio"].(string)
	if !filepath.IsAbs(path) {
		t.Fatalf("ref_audio 应该是绝对路径，实际 %q", path)
	}
	if filepath.Base(path) != saved.ID {
		t.Fatalf("ref_audio 应该指向库里那条，实际 %q", path)
	}
	if payload["ref_text"] != "参考文本" {
		t.Fatalf("ref_text 应该被 trim 后带上，实际 %v", payload["ref_text"])
	}
}

func TestSynthExtraAcceptsAbsolutePath(t *testing.T) {
	c := newCore(t)
	path := filepath.Join(t.TempDir(), "ref.wav")
	if err := os.WriteFile(path, []byte(testWAV(1)), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := c.synthExtra(models.ModelSpec{ID: "xtts", Clone: true}, SynthRequest{RefAudio: path})
	if err != nil {
		t.Fatalf("绝对路径应该放行: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["ref_audio"] != path {
		t.Fatalf("ref_audio 应该原样带上，实际 %v", payload["ref_audio"])
	}
	if _, ok := payload["ref_text"]; ok {
		t.Fatal("没给参考文本时不该塞 ref_text")
	}
}

func TestSynthExtraKeepsUserExtra(t *testing.T) {
	c := newCore(t)
	path := filepath.Join(t.TempDir(), "ref.wav")
	if err := os.WriteFile(path, []byte(testWAV(1)), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := c.synthExtra(models.ModelSpec{ID: "xtts", Clone: true}, SynthRequest{
		RefAudio: path,
		Extra:    json.RawMessage(`{"guidance_scale":1.5}`),
	})
	if err != nil {
		t.Fatalf("synthExtra: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["guidance_scale"] != 1.5 {
		t.Fatalf("用户 extra 应该保留，实际 %v", payload)
	}
	if payload["ref_audio"] != path {
		t.Fatalf("ref_audio 应该合并进去，实际 %v", payload)
	}
}

func TestSynthExtraWithoutRefAudioKeepsExtra(t *testing.T) {
	c := newCore(t)
	in := json.RawMessage(`{"temperature":0.3}`)
	raw, err := c.synthExtra(models.ModelSpec{ID: "kokoro"}, SynthRequest{Extra: in})
	if err != nil {
		t.Fatalf("synthExtra: %v", err)
	}
	if string(raw) != string(in) {
		t.Fatalf("没有参考音频时应该原样透传，实际 %s", raw)
	}
	if raw, err := c.synthExtra(models.ModelSpec{ID: "kokoro"}, SynthRequest{}); err != nil || raw != nil {
		t.Fatalf("什么都没有时应该返回 nil，实际 %s / %v", raw, err)
	}
}

func TestVoicesCRUD(t *testing.T) {
	c := newCore(t)
	saved, err := c.SaveVoice("ref.wav", bytes.NewReader(testWAV(1)))
	if err != nil {
		t.Fatalf("SaveVoice: %v", err)
	}
	list, err := c.ListVoices()
	if err != nil || len(list) != 1 {
		t.Fatalf("ListVoices = %v, %v", list, err)
	}
	if err := c.DeleteVoice(saved.ID); err != nil {
		t.Fatalf("DeleteVoice: %v", err)
	}
	list, _ = c.ListVoices()
	if len(list) != 0 {
		t.Fatalf("删完应该是空的，实际 %+v", list)
	}
}

// testWAV 造一段 16bit 单声道 PCM wav（16 kHz）。
func testWAV(seconds int) []byte {
	const rate = 16000
	data := make([]byte, seconds*rate*2)
	out := make([]byte, 0, 44+len(data))
	put32 := func(v uint32) {
		out = append(out, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
	}
	put16 := func(v uint16) { out = append(out, byte(v), byte(v>>8)) }
	out = append(out, "RIFF"...)
	put32(uint32(36 + len(data)))
	out = append(out, "WAVEfmt "...)
	put32(16)
	put16(1)
	put16(1)
	put32(rate)
	put32(rate * 2)
	put16(2)
	put16(16)
	out = append(out, "data"...)
	put32(uint32(len(data)))
	return append(out, data...)
}
