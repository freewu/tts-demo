// Package pythons 管理 python 解释器：探测系统 python、下载并托管独立版本、持久化选择。
//
// 两条获取途径：
//  1. **系统 python**：扫 PATH / Windows 注册目录 / pyenv / uv 安装目录；
//  2. **应用内下载**：从 python-build-standalone 拉取 `install_only` 包，
//     解压到 `$TTS_HOME/pythons/<version>`，删掉应用即彻底干净。
//
// venv 永远建在 `$TTS_HOME/venv`，基础解释器由 Manager.Selected 决定；
// 选择写入 `$TTS_HOME/config/python.toml`，留空表示"自动探测系统 python"。
//
// python-build-standalone: https://github.com/astral-sh/python-build-standalone
package pythons

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/bluefrog/tts-manager/internal/events"
	"github.com/bluefrog/tts-manager/internal/paths"
)

// minMinor 低于该版本无法装 torch / onnxruntime 之类依赖。
const (
	minMajor = 3
	minMinor = 9
)

const pbsRepo = "astral-sh/python-build-standalone"

// defaultMirrors 是直连 GitHub 失败时的镜像前缀（可用 `TTS_PBS_MIRROR` 覆盖/追加）。
var defaultMirrors = []string{"https://ghfast.top/", "https://ghproxy.net/"}

const probeTimeout = 10 * time.Second

// RecommendedVersions 是 UI 里默认展示的推荐版本。
var RecommendedVersions = []string{"3.12", "3.11", "3.10"}

// Interpreter 是一个可用的解释器。
type Interpreter struct {
	// ID 是稳定的绝对路径（也是选择时持久化的值）。
	ID   string `json:"id"`
	Path string `json:"path"`
	// Version 形如 `3.12.7`。
	Version string `json:"version"`
	// Source 是 `managed` | `system` | `uv` | `env`。
	Source string `json:"source"`
	// Label 是展示用名字：`CPython 3.12.7 (应用内置)`。
	Label string `json:"label"`
	// Usable 表示版本是否满足 >= 3.9。
	Usable bool `json:"usable"`
	// Selected 表示是否是当前选中项。
	Selected bool `json:"selected"`
}

// Report 是 python 管理面板的数据。
type Report struct {
	// Selected 是当前 venv 使用的基础解释器。
	Selected *string `json:"selected"`
	// Auto 是自动探测到的系统解释器（未选中时生效的那一个）。
	Auto         *string           `json:"auto"`
	Interpreters []Interpreter     `json:"interpreters"`
	Managed      map[string]string `json:"managed"`
	ManagedBytes uint64            `json:"managed_bytes"`
	// Platform 是平台标识（如 `x86_64-pc-windows-msvc`），用于提示能否下载。
	Platform    string   `json:"platform"`
	CanDownload bool     `json:"can_download"`
	Recommended []string `json:"recommended"`
	Message     string   `json:"message"`
}

// Manager 是解释器管理器。
type Manager struct {
	paths *paths.Paths
	http  *http.Client

	mu    sync.Mutex
	cache *Report
	at    time.Time
}

// New 建管理器。
func New(p *paths.Paths) *Manager {
	return &Manager{
		paths: p,
		http: &http.Client{
			Timeout: 600 * time.Second,
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				MaxIdleConns:          8,
				IdleConnTimeout:       60 * time.Second,
				TLSHandshakeTimeout:   20 * time.Second,
				ResponseHeaderTimeout: 60 * time.Second,
			},
		},
	}
}

// Paths 返回目录布局。
func (m *Manager) Paths() *paths.Paths { return m.paths }

type settings struct {
	Base *string `toml:"base"`
}

// Selected 读取持久化的基础解释器（不存在或已删除则视为未选择）。
func (m *Manager) Selected() *string {
	raw, err := os.ReadFile(m.paths.PythonSettingsFile())
	if err != nil {
		return nil
	}
	var cfg settings
	if _, err := toml.Decode(string(raw), &cfg); err != nil {
		return nil
	}
	if cfg.Base == nil {
		return nil
	}
	path := strings.TrimSpace(*cfg.Base)
	if path == "" {
		return nil
	}
	if !fileExists(path) {
		return nil
	}
	return &path
}

// Configured 返回配置里记录的基础解释器原文（即使文件已被删除也能读到）。
func (m *Manager) Configured() *string {
	raw, err := os.ReadFile(m.paths.PythonSettingsFile())
	if err != nil {
		return nil
	}
	var cfg settings
	if _, err := toml.Decode(string(raw), &cfg); err != nil {
		return nil
	}
	if cfg.Base == nil || strings.TrimSpace(*cfg.Base) == "" {
		return nil
	}
	return cfg.Base
}

// Select 写入选择；nil / 空表示交回系统自动探测。
func (m *Manager) Select(base *string) error {
	file := m.paths.PythonSettingsFile()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	body := "base = \"\"\n"
	if base != nil {
		encoded, err := json.Marshal(*base)
		if err != nil {
			return err
		}
		body = "base = " + string(encoded) + "\n"
	}
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", file, err)
	}
	m.InvalidateCache()
	return nil
}

// InvalidateCache 丢掉 10 秒缓存。
func (m *Manager) InvalidateCache() {
	m.mu.Lock()
	m.cache = nil
	m.mu.Unlock()
}

// Report 返回完整报告（解释器列表 + 已安装版本），带 10 秒缓存。
func (m *Manager) Report(refresh bool) Report {
	if !refresh {
		m.mu.Lock()
		if m.cache != nil && time.Since(m.at) < 10*time.Second {
			cached := *m.cache
			m.mu.Unlock()
			return cached
		}
		m.mu.Unlock()
	}

	selected := m.Selected()
	interpreters := m.detectAll(selected)

	var auto *string
	for _, item := range interpreters {
		if item.Source != "managed" && item.Usable {
			path := item.Path
			auto = &path
			break
		}
	}

	managed := map[string]string{}
	var managedBytes uint64
	for _, dir := range m.installedVersionDirs() {
		exe, ok := interpreterIn(dir)
		if !ok {
			continue
		}
		version := filepath.Base(dir)
		managed[version] = exe
		managedBytes += dirSize(dir)
	}

	triple, hasTriple := platformTriple()
	platform := "unsupported"
	if hasTriple {
		platform = triple
	}
	message := "没有发现任何可用的 python，可在下方下载一个独立版本"
	if len(interpreters) > 0 {
		message = fmt.Sprintf("共发现 %d 个解释器，应用内已托管 %d 个版本", len(interpreters), len(managed))
	}

	report := Report{
		Selected:     selected,
		Auto:         auto,
		Interpreters: interpreters,
		Managed:      managed,
		ManagedBytes: managedBytes,
		Platform:     platform,
		CanDownload:  hasTriple,
		Recommended:  append([]string{}, RecommendedVersions...),
		Message:      message,
	}

	m.mu.Lock()
	m.cache = &report
	m.at = time.Now()
	m.mu.Unlock()
	return report
}

type candidate struct {
	program string
	args    []string
	source  string
}

func (m *Manager) detectAll(selected *string) []Interpreter {
	seen := []string{}
	out := []Interpreter{}
	selectedKey := ""
	if selected != nil {
		selectedKey = canonicalString(*selected)
	}

	for _, cand := range m.candidates() {
		probed, ok := probe(cand, probeTimeout)
		if !ok {
			continue
		}
		// 托管版本用托管目录里的路径，避免 symlink 解析到系统 python
		if cand.source == "managed" && fileExists(cand.program) {
			probed.executable = cand.program
		}
		// 托管版本按自身路径去重（否则会被 symlink 解析成系统 python 而合并）
		key := canonicalString(probed.executable)
		if cand.source == "managed" {
			key = strings.ToLower(cand.program)
		}
		if contains(seen, key) {
			continue
		}
		seen = append(seen, key)

		major, minor, ok := parseVersion(probed.version)
		usable := ok && (major > minMajor || (major == minMajor && minor >= minMinor))
		label := fmt.Sprintf("CPython %s · %s", probed.version, sourceLabel(cand.source))
		if !usable {
			label += "（版本过低）"
		}
		out = append(out, Interpreter{
			ID:       probed.executable,
			Path:     probed.executable,
			Version:  probed.version,
			Source:   cand.source,
			Label:    label,
			Usable:   usable,
			Selected: selectedKey != "" && selectedKey == key,
		})
	}
	return out
}

// candidates 候选解释器：先选中的，再环境变量，再应用内置，再 PATH，最后扫描已知安装目录。
func (m *Manager) candidates() []candidate {
	out := []candidate{}

	if base := m.Selected(); base != nil {
		out = append(out, candidate{program: *base, source: "system"})
	}
	for _, key := range []string{"TTS_PYTHON", "TTS_PY"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			out = append(out, candidate{program: value, source: "env"})
		}
	}

	for _, dir := range m.installedVersionDirs() {
		if exe, ok := interpreterIn(dir); ok {
			out = append(out, candidate{program: exe, source: "managed"})
		}
	}

	for _, name := range []string{"python3", "python"} {
		out = append(out, candidate{program: name, source: "system"})
	}
	if runtime.GOOS == "windows" {
		out = append(out, candidate{program: "py", args: []string{"-3"}, source: "system"})
	}

	for _, path := range systemLocations() {
		out = append(out, candidate{program: path, source: "system"})
	}
	for _, path := range uvLocations() {
		out = append(out, candidate{program: path, source: "uv"})
	}

	// 不能把我们自己的 venv 当基础解释器
	venv := canonicalString(m.paths.VenvDir())
	filtered := out[:0]
	for _, cand := range out {
		if strings.HasPrefix(canonicalString(cand.program), venv) {
			continue
		}
		filtered = append(filtered, cand)
	}
	return filtered
}

func (m *Manager) installedVersionDirs() []string {
	entries, err := os.ReadDir(m.paths.PythonsDir())
	if err != nil {
		return []string{}
	}
	out := []string{}
	for _, entry := range entries {
		if entry.IsDir() {
			out = append(out, filepath.Join(m.paths.PythonsDir(), entry.Name()))
		}
	}
	sort.Strings(out)
	return out
}

// Install 从 python-build-standalone 下载并安装一个版本（如 `3.12` / `3.12.7`）。
func (m *Manager) Install(version string, bus *events.EventBus) (string, error) {
	version = strings.TrimSpace(version)
	if version == "" {
		return "", fmt.Errorf("请提供要安装的 python 版本，例如 3.12")
	}
	triple, ok := platformTriple()
	if !ok {
		return "", fmt.Errorf("当前平台不支持自动下载 python")
	}

	for _, dir := range m.installedVersionDirs() {
		name := filepath.Base(dir)
		if name == version || strings.HasPrefix(name, version+".") {
			bus.Warn("python", "python "+name+" 已经安装，跳过下载")
			return name, nil
		}
	}

	bus.Env("installing", "准备下载 python "+version)
	asset, err := m.findAsset(version, triple, bus)
	if err != nil {
		return "", err
	}
	bus.Info("python", fmt.Sprintf("下载 %s (%.1f MB)", asset.name, float64(asset.size)/1e6))

	if err := os.MkdirAll(m.paths.PythonsDir(), 0o755); err != nil {
		return "", err
	}
	tmp := filepath.Join(m.paths.PythonsDir(), ".download.tar.gz")
	if err := m.download(asset.url, tmp, asset.size, bus); err != nil {
		return "", err
	}

	bus.Info("python", "解压 "+asset.name+"…")
	dest := filepath.Join(m.paths.PythonsDir(), asset.version)
	if _, err := os.Stat(dest); err == nil {
		_ = os.RemoveAll(dest)
	}
	if err := extractTarball(tmp, dest); err != nil {
		return "", err
	}
	_ = os.Remove(tmp)

	exe, ok := interpreterIn(dest)
	if !ok {
		return "", fmt.Errorf("解压后没有找到 python 可执行文件")
	}
	probed, ok := probe(candidate{program: exe, source: "managed"}, probeTimeout)
	if !ok {
		return "", fmt.Errorf("python %s 无法启动", exe)
	}

	if err := writeInstallMarker(dest, probed.version, asset.name); err != nil {
		return "", err
	}
	m.InvalidateCache()
	bus.Env("ready", "python "+probed.version+" 安装完成")
	return probed.version, nil
}

// Remove 删除应用内托管的某个版本。
func (m *Manager) Remove(version string, bus *events.EventBus) error {
	removed := false
	for _, dir := range m.installedVersionDirs() {
		if filepath.Base(dir) != version {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("删除 %s 失败（venv 可能正在使用它）: %w", dir, err)
		}
		bus.Info("python", "已删除 python "+version)
		removed = true
	}
	if !removed {
		return fmt.Errorf("没有找到已安装的 python %s", version)
	}
	if cfg := m.Configured(); cfg != nil && strings.Contains(*cfg, version) {
		if err := m.Select(nil); err != nil {
			return err
		}
		bus.Warn("python", "被删除的版本是当前选择，已回退到系统 python")
	}
	m.InvalidateCache()
	return nil
}

// AvailableVersions 返回可下载版本列表（GitHub release 里的 cpython asset）。
func (m *Manager) AvailableVersions(bus *events.EventBus) ([]string, error) {
	triple, ok := platformTriple()
	if !ok {
		return nil, fmt.Errorf("当前平台不支持自动下载 python")
	}
	assets, err := m.releaseAssets(bus)
	if err != nil {
		return nil, err
	}
	versions := []string{}
	for _, asset := range assets {
		if !strings.Contains(asset.name, triple) || !strings.Contains(asset.name, "install_only") {
			continue
		}
		rest, found := strings.CutPrefix(asset.name, "cpython-")
		if !found {
			continue
		}
		version, _, found := strings.Cut(rest, "+")
		if !found {
			continue
		}
		if _, _, ok := parseVersion(version); ok {
			versions = append(versions, version)
		}
	}
	sort.Slice(versions, func(i, j int) bool { return versionKey(versions[i]) > versionKey(versions[j]) })
	deduped := versions[:0]
	var last string
	for idx, version := range versions {
		if idx > 0 && version == last {
			continue
		}
		last = version
		deduped = append(deduped, version)
	}
	return deduped, nil
}

type asset struct {
	version string
	name    string
	url     string
	size    uint64
}

func (m *Manager) releaseAssets(bus *events.EventBus) ([]asset, error) {
	repo := strings.TrimSpace(os.Getenv("TTS_PBS_REPO"))
	if repo == "" {
		repo = pbsRepo
	}
	tag := strings.TrimSpace(os.Getenv("TTS_PBS_TAG"))
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)
	if tag != "" {
		url = fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/%s", repo, tag)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := m.http.Do(req)
	if err != nil {
		bus.Warn("python", "访问 GitHub 失败: "+err.Error())
		return nil, fmt.Errorf("访问 GitHub 失败: %v（可设置 GITHUB_TOKEN 或 TTS_PBS_TAG/TTS_PBS_REPO）", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("GitHub API 返回 %d", resp.StatusCode)
	}

	var release struct {
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
			Size uint64 `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return nil, fmt.Errorf("解析 GitHub release 失败: %w", err)
	}
	out := make([]asset, 0, len(release.Assets))
	for _, item := range release.Assets {
		version := ""
		if rest, ok := strings.CutPrefix(item.Name, "cpython-"); ok {
			if value, _, found := strings.Cut(rest, "+"); found {
				version = value
			}
		}
		out = append(out, asset{version: version, name: item.Name, url: item.URL, size: item.Size})
	}
	return out, nil
}

func (m *Manager) findAsset(version, triple string, bus *events.EventBus) (asset, error) {
	assets, err := m.releaseAssets(bus)
	if err != nil {
		return asset{}, err
	}
	prefix := "cpython-" + version
	candidates := []asset{}
	for _, item := range assets {
		matches := strings.HasPrefix(item.name, prefix+".") || strings.HasPrefix(item.name, prefix+"+")
		if !matches {
			continue
		}
		if !strings.Contains(item.name, triple) || !strings.Contains(item.name, "install_only") {
			continue
		}
		if !strings.HasSuffix(item.name, ".tar.gz") {
			continue
		}
		candidates = append(candidates, item)
	}
	for _, item := range candidates {
		if !strings.Contains(item.name, "stripped") {
			return item, nil
		}
	}
	if len(candidates) > 0 {
		return candidates[0], nil
	}
	return asset{}, fmt.Errorf("没有找到 python %s 的 %s 安装包，换个版本试试", version, triple)
}

// download 下载安装包：直连失败时按 `TTS_PBS_MIRROR` / 内置镜像重试。
func (m *Manager) download(url, dest string, size uint64, bus *events.EventBus) error {
	candidates := []string{url}
	if mirror := strings.TrimSpace(os.Getenv("TTS_PBS_MIRROR")); mirror != "" {
		candidates = append(candidates, withMirror(mirror, url))
	}
	for _, mirror := range defaultMirrors {
		candidates = append(candidates, withMirror(mirror, url))
	}

	var lastErr error
	for idx, candidateURL := range candidates {
		if idx > 0 {
			bus.Warn("python", "直连失败，尝试镜像 "+candidateURL)
		}
		if err := m.downloadFrom(candidateURL, dest, size, bus); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("下载失败")
}

func (m *Manager) downloadFrom(url, dest string, size uint64, bus *events.EventBus) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := m.http.Do(req)
	if err != nil {
		return fmt.Errorf("下载 %s 失败: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("下载失败: HTTP %d", resp.StatusCode)
	}

	total := uint64(resp.ContentLength)
	if total == 0 || total == ^uint64(0) {
		total = size
	}
	if total == 0 {
		total = 1
	}

	file, err := os.Create(dest)
	if err != nil {
		return fmt.Errorf("创建 %s 失败: %w", dest, err)
	}
	defer file.Close()

	buf := make([]byte, 256*1024)
	var written uint64
	lastPct := int64(-1)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := file.Write(buf[:n]); err != nil {
				return err
			}
			written += uint64(n)
			pct := int64(float64(written) / float64(total) * 100)
			if pct >= lastPct+5 {
				lastPct = pct
				percent := float64(pct)
				bus.Progress("python", "download", &percent, fmt.Sprintf(
					"下载中 %d%%（%.1f/%.1f MB）", pct, float64(written)/1e6, float64(total)/1e6))
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if err := file.Sync(); err != nil {
		return err
	}
	full := 100.0
	bus.Progress("python", "download", &full, "下载完成")
	return nil
}

func sourceLabel(source string) string {
	switch source {
	case "managed":
		return "应用内置"
	case "uv":
		return "uv 托管"
	case "env":
		return "环境变量"
	default:
		return "系统"
	}
}

// withMirror 把 `https://github.com/...` 拼成 `https://mirror/https://github.com/...`。
func withMirror(mirror, url string) string {
	if strings.Contains(mirror, "{url}") {
		return strings.ReplaceAll(mirror, "{url}", url)
	}
	return strings.TrimRight(mirror, "/") + "/" + url
}

func canonicalString(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(abs)
	}
	return abs
}

// parseVersion 把 `3.12.7` 解析成 (3, 12)。
func parseVersion(version string) (int, int, bool) {
	clean := strings.TrimSpace(version)
	for len(clean) > 0 && !(clean[0] >= '0' && clean[0] <= '9') {
		clean = clean[1:]
	}
	parts := strings.Split(clean, ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	minorText := parts[1]
	minor := 0
	for idx, ch := range minorText {
		if ch < '0' || ch > '9' {
			minorText = minorText[:idx]
			break
		}
	}
	if minorText != "" {
		parsed, err := strconv.Atoi(minorText)
		if err != nil {
			return 0, 0, false
		}
		minor = parsed
	}
	return major, minor, true
}

func versionKey(version string) int {
	key := 0
	for _, part := range strings.Split(version, ".") {
		value, err := strconv.Atoi(part)
		if err != nil {
			value = 0
		}
		key = key*1000 + value
	}
	return key
}

type probeResult struct {
	version    string
	executable string
}

// probe 运行一次解释器，返回版本与真实可执行文件路径。
func probe(cand candidate, timeout time.Duration) (probeResult, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	args := append(append([]string{}, cand.args...), "-c",
		"import sys;print('%d.%d.%d' % sys.version_info[:3]);print(sys.executable)")
	cmd := exec.CommandContext(ctx, cand.program, args...)
	out, err := cmd.Output()
	if err != nil {
		return probeResult{}, false
	}
	lines := []string{}
	for _, line := range strings.Split(string(out), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	if len(lines) == 0 {
		return probeResult{}, false
	}
	version := lines[0]
	if _, _, ok := parseVersion(version); !ok {
		return probeResult{}, false
	}
	executable := cand.program
	if len(lines) > 1 {
		executable = lines[1]
	}
	return probeResult{version: version, executable: executable}, true
}

// interpreterIn 在版本目录里找解释器。
func interpreterIn(dir string) (string, bool) {
	candidates := []string{
		filepath.Join(dir, "bin", "python3"),
		filepath.Join(dir, "bin", "python"),
	}
	if runtime.GOOS == "windows" {
		candidates = []string{
			filepath.Join(dir, "python.exe"),
			filepath.Join(dir, "install", "python.exe"),
		}
	}
	for _, path := range candidates {
		if fileExists(path) {
			return path, true
		}
	}
	return "", false
}

func writeInstallMarker(dir, version, assetName string) error {
	payload := map[string]any{
		"version":      version,
		"asset":        assetName,
		"installed_at": time.Now().UnixMilli(),
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ".tts-install.json"), raw, 0o644)
}

func dirSize(dir string) uint64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var total uint64
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if entry.IsDir() {
			total += dirSize(path)
			continue
		}
		total += uint64(info.Size())
	}
	return total
}

func extractTarball(archive, dest string) error {
	file, err := os.Open(archive)
	if err != nil {
		return fmt.Errorf("打开 %s 失败: %w", archive, err)
	}
	defer file.Close()

	gz, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("解压 %s 失败: %w", archive, err)
	}
	defer gz.Close()

	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		rel, ok := strings.CutPrefix(filepath.ToSlash(header.Name), "python/")
		if !ok || rel == "" {
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(rel))
		// 防目录穿越
		if !strings.HasPrefix(filepath.Clean(target), filepath.Clean(dest)+string(os.PathSeparator)) {
			continue
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return fmt.Errorf("解压 %s 失败: %w", target, err)
			}
		case tar.TypeSymlink:
			_ = os.MkdirAll(filepath.Dir(target), 0o755)
			_ = os.Remove(target)
			if err := os.Symlink(header.Linkname, target); err != nil {
				continue
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("解压 %s 失败: %w", target, err)
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(header.Mode)&0o777)
			if err != nil {
				return fmt.Errorf("解压 %s 失败: %w", target, err)
			}
			if _, err := io.Copy(out, reader); err != nil {
				out.Close()
				return fmt.Errorf("解压 %s 失败: %w", target, err)
			}
			out.Close()
		}
	}
}

// PlatformTriple 是 python-build-standalone 的平台标识。
func platformTriple() (string, bool) {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "windows/amd64":
		return "x86_64-pc-windows-msvc", true
	case "windows/arm64":
		return "aarch64-pc-windows-msvc", true
	case "linux/amd64":
		return "x86_64-unknown-linux-gnu", true
	case "linux/arm64":
		return "aarch64-unknown-linux-gnu", true
	case "darwin/amd64":
		return "x86_64-apple-darwin", true
	case "darwin/arm64":
		return "aarch64-apple-darwin", true
	default:
		return "", false
	}
}

// systemLocations 是 Windows 上常见的 python 安装位置（PATH 里没有时兜底）。
func systemLocations() []string {
	out := []string{}
	if runtime.GOOS == "windows" {
		roots := []string{}
		for _, key := range []string{"LOCALAPPDATA", "PROGRAMFILES", "PROGRAMFILES(X86)"} {
			if value := strings.TrimSpace(os.Getenv(key)); value != "" {
				roots = append(roots, value)
			}
		}
		if home := strings.TrimSpace(os.Getenv("USERPROFILE")); home != "" {
			roots = append(roots, filepath.Join(home, ".pyenv", "pyenv-win", "shims"))
			roots = append(roots, filepath.Join(home, "scoop", "shims"))
		}
		for _, root := range roots {
			collectPythonExes(filepath.Join(root, "Programs", "Python"), &out)
			collectPythonExes(filepath.Join(root, "Python"), &out)
		}
	} else {
		for _, dir := range []string{"/usr/bin", "/usr/local/bin", "/opt/homebrew/bin"} {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				name := entry.Name()
				if strings.HasPrefix(name, "python3") && len(name) <= 10 {
					out = append(out, filepath.Join(dir, name))
				}
			}
		}
	}
	sort.Strings(out)
	deduped := out[:0]
	var last string
	for idx, path := range out {
		if idx > 0 && path == last {
			continue
		}
		last = path
		deduped = append(deduped, path)
	}
	return deduped
}

func collectPythonExes(root string, out *[]string) {
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		if entry.IsDir() {
			exe := filepath.Join(path, "python.exe")
			if fileExists(exe) {
				*out = append(*out, exe)
			}
			continue
		}
		if entry.Name() == "python.exe" {
			*out = append(*out, path)
		}
	}
}

// uvLocations 是 uv 托管的 python（`~/.local/share/uv/python/cpython-3.12.7-.../bin/python3`）。
func uvLocations() []string {
	roots := []string{}
	if dir := strings.TrimSpace(os.Getenv("UV_PYTHON_INSTALL_DIR")); dir != "" {
		roots = append(roots, dir)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if dir, err := os.UserConfigDir(); err == nil && dir != "" {
			roots = append(roots, filepath.Join(dir, "uv", "python"))
		}
		roots = append(roots, filepath.Join(home, ".local", "share", "uv", "python"))
		roots = append(roots, filepath.Join(home, "AppData", "Roaming", "uv", "python"))
	}
	out := []string{}
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if exe, ok := interpreterIn(filepath.Join(root, entry.Name())); ok {
				out = append(out, exe)
			}
		}
	}
	return out
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}
