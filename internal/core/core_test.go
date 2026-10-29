package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bluefrog/tts-manager/internal/events"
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

func TestInitCreatesUserCatalogAndSources(t *testing.T) {
	c := newCore(t)

	if _, err := os.Stat(c.Paths.ConfigFile()); err != nil {
		t.Fatalf("首次启动应把内置清单写到用户目录：%v", err)
	}
	if len(c.Catalog.All()) == 0 {
		t.Fatal("清单为空")
	}
	if _, err := c.Spec("mock"); err != nil {
		t.Fatalf("mock 应该在清单里：%v", err)
	}
	if _, err := c.Spec("不存在的模型"); err == nil {
		t.Fatal("未知模型应该报错")
	}
}

func TestWeightsStatusWithoutRepoIsReady(t *testing.T) {
	c := newCore(t)
	spec, err := c.Spec("mock")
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
	if len(list) != len(c.Catalog.All()) {
		t.Fatalf("列表条数 = %d，清单 %d", len(list), len(c.Catalog.All()))
	}
	for idx, info := range list {
		if info.ID != c.Catalog.All()[idx].ID {
			t.Fatalf("顺序不一致：%s != %s", info.ID, c.Catalog.All()[idx].ID)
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
