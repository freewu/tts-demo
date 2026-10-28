//! Python 解释器管理：探测系统 python、下载并托管独立版本、持久化选择。
//!
//! 两条获取途径：
//! 1. **系统 python**：扫 PATH / Windows 注册目录 / pyenv / uv 安装目录；
//! 2. **应用内下载**：从 [python-build-standalone] 拉取 `install_only` 包，
//!    解压到 `$TTS_HOME/pythons/<version>`，删掉应用即彻底干净。
//!
//! venv 永远建在 `$TTS_HOME/venv`，基础解释器由 [`PythonManager::selected`] 决定；
//! 选择写入 `$TTS_HOME/config/python.toml`，留空表示"自动探测系统 python"。
//!
//! [python-build-standalone]: https://github.com/astral-sh/python-build-standalone

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::time::Duration;

use anyhow::{anyhow, bail, Context, Result};
use serde::{Deserialize, Serialize};
use std::sync::Mutex;
use tokio::process::Command;

use crate::events::EventBus;
use crate::paths::Paths;

/// 低于该版本无法装 torch / onnxruntime 之类依赖。
const MIN_MINOR: (u32, u32) = (3, 9);

const PBS_REPO: &str = "astral-sh/python-build-standalone";

/// 直连 GitHub 失败时的镜像前缀（可用 `TTS_PBS_MIRROR` 覆盖/追加）。
const DEFAULT_MIRRORS: &[&str] = &["https://ghfast.top/", "https://ghproxy.net/"];
const PROBE_TIMEOUT: Duration = Duration::from_secs(10);

/// 期望的最小/推荐版本（UI 里默认展示）。
pub const RECOMMENDED_VERSIONS: &[&str] = &["3.12", "3.11", "3.10"];

fn now_ms() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_millis() as u64)
        .unwrap_or(0)
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct Interpreter {
    /// 稳定的绝对路径（也是选择时持久化的值）。
    pub id: String,
    pub path: String,
    /// `3.12.7`
    pub version: String,
    /// `managed` | `system` | `uv` | `env`
    pub source: String,
    /// 展示用名字：`CPython 3.12.7 (应用内置)`。
    pub label: String,
    /// 版本是否满足 >= 3.9。
    pub usable: bool,
    /// 是否是当前选中项。
    pub selected: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct PythonReport {
    /// 当前 venv 使用的基础解释器。
    pub selected: Option<String>,
    /// 自动探测到的系统解释器（未选中时生效的那一个）。
    pub auto: Option<String>,
    pub interpreters: Vec<Interpreter>,
    /// 应用内已安装版本 -> 解释器路径。
    pub managed: BTreeMap<String, String>,
    /// 已安装版本占用的字节数。
    pub managed_bytes: u64,
    /// 平台标识（如 `x86_64-pc-windows-msvc`），用于提示能否下载。
    pub platform: String,
    /// 是否可以联网下载新版本。
    pub can_download: bool,
    pub recommended: Vec<String>,
    pub message: String,
}

pub struct PythonManager {
    paths: Paths,
    client: reqwest::Client,
    cache: Mutex<Option<(std::time::Instant, PythonReport)>>,
}

impl PythonManager {
    pub fn new(paths: Paths) -> Self {
        let client = reqwest::Client::builder()
            .user_agent(concat!("tts-manager/", env!("CARGO_PKG_VERSION")))
            .connect_timeout(Duration::from_secs(15))
            .timeout(Duration::from_secs(600))
            .build()
            .unwrap_or_default();
        Self {
            paths,
            client,
            cache: Mutex::new(None),
        }
    }

    pub fn paths(&self) -> &Paths {
        &self.paths
    }

    // ------------------------------------------------------------ 选择

    /// 读取持久化的基础解释器（不存在或已删除则视为未选择）。
    pub fn selected(&self) -> Option<PathBuf> {
        let raw = std::fs::read_to_string(self.paths.python_settings_file()).ok()?;
        let cfg: Settings = toml::from_str(&raw).ok()?;
        let base = cfg.base?;
        let path = PathBuf::from(base.trim());
        path.is_file().then_some(path)
    }

    /// 配置里记录的基础解释器原文（即使文件已被删除也能读到）。
    pub fn configured(&self) -> Option<String> {
        let raw = std::fs::read_to_string(self.paths.python_settings_file()).ok()?;
        let cfg: Settings = toml::from_str(&raw).ok()?;
        cfg.base.filter(|b| !b.trim().is_empty())
    }

    /// 写入选择；`None` / 空表示交回系统自动探测。
    pub fn select(&self, base: Option<&Path>) -> Result<()> {
        let path = self.paths.python_settings_file();
        if let Some(parent) = path.parent() {
            std::fs::create_dir_all(parent).ok();
        }
        let body = match base {
            Some(p) => format!("base = {}\n", toml_string(&p.display().to_string())),
            None => "base = \"\"\n".to_string(),
        };
        std::fs::write(&path, body).with_context(|| format!("写入 {} 失败", path.display()))?;
        self.invalidate_cache();
        Ok(())
    }

    pub fn invalidate_cache(&self) {
        if let Ok(mut guard) = self.cache.try_lock() {
            *guard = None;
        }
    }

    // ------------------------------------------------------------ 探测

    /// 完整报告（解释器列表 + 已安装版本），带 10 秒缓存。
    pub async fn report(&self, refresh: bool) -> PythonReport {
        if !refresh {
            if let Ok(guard) = self.cache.lock() {
                if let Some((at, cached)) = guard.as_ref() {
                    if at.elapsed() < Duration::from_secs(10) {
                        return cached.clone();
                    }
                }
            }
        }

        let selected = self.selected();
        let mut interpreters = self.detect_all(selected.as_deref()).await;
        let auto = interpreters
            .iter()
            .find(|i| i.source != "managed" && i.usable)
            .map(|i| i.path.clone());

        let mut managed = BTreeMap::new();
        let mut managed_bytes = 0u64;
        for dir in self.installed_version_dirs() {
            let Ok(Some(exe)) = interpreter_in(&dir) else {
                continue;
            };
            let version = dir
                .file_name()
                .map(|s| s.to_string_lossy().to_string())
                .unwrap_or_default();
            managed.insert(version, exe.path.clone());
            managed_bytes += dir_size(&dir);
            if let Some(item) = interpreters.iter_mut().find(|i| i.path == exe.path) {
                item.selected = selected.as_deref() == Some(Path::new(&exe.path));
            }
        }

        let platform = platform_triple().unwrap_or_else(|| "unsupported".into());
        let can_download = platform_triple().is_some();
        let message = if !interpreters.is_empty() {
            format!(
                "共发现 {} 个解释器，应用内已托管 {} 个版本",
                interpreters.len(),
                managed.len()
            )
        } else {
            "没有发现任何可用的 python，可在下方下载一个独立版本".to_string()
        };

        let report = PythonReport {
            selected: selected.as_ref().map(|p| p.display().to_string()),
            auto,
            interpreters,
            managed,
            managed_bytes,
            platform,
            can_download,
            recommended: RECOMMENDED_VERSIONS.iter().map(|s| s.to_string()).collect(),
            message,
        };
        if let Ok(mut guard) = self.cache.lock() {
            *guard = Some((std::time::Instant::now(), report.clone()));
        }
        report
    }

    async fn detect_all(&self, selected: Option<&Path>) -> Vec<Interpreter> {
        let mut seen: Vec<String> = Vec::new();
        let mut out: Vec<Interpreter> = Vec::new();
        let selected = selected.map(canonical_string);

        for cand in self.candidates() {
            let Some(mut probe) = probe(&cand, PROBE_TIMEOUT).await else {
                continue;
            };
            // 托管版本用托管目录里的路径，避免 symlink 解析到系统 python
            if cand.source == "managed" && Path::new(&cand.program).is_file() {
                probe.executable = cand.program.clone();
            }
            // 托管版本按自身路径去重（否则会被 symlink 解析成系统 python 而合并）
            let key = if cand.source == "managed" {
                cand.program.to_lowercase()
            } else {
                canonical_string(Path::new(&probe.executable))
            };
            if seen.contains(&key) {
                continue;
            }
            seen.push(key.clone());
            let (major, minor) = parse_version(&probe.version).unwrap_or((0, 0));
            let usable = (major, minor) >= MIN_MINOR;
            let selected_flag = selected.as_deref() == Some(key.as_str());
            let label = format!(
                "CPython {} · {}{}",
                probe.version,
                source_label(&cand.source),
                if usable { "" } else { "（版本过低）" }
            );
            out.push(Interpreter {
                id: probe.executable.clone(),
                path: probe.executable,
                version: probe.version,
                source: cand.source,
                label,
                usable,
                selected: selected_flag,
            });
        }
        out
    }

    /// 候选解释器：先选中的，再环境变量，再 PATH，最后扫描已知安装目录。
    fn candidates(&self) -> Vec<Candidate> {
        let mut out: Vec<Candidate> = Vec::new();

        if let Some(base) = self.selected() {
            out.push(Candidate::new(base.display().to_string(), "system"));
        }
        for key in ["TTS_PYTHON", "TTS_PY"] {
            if let Ok(v) = std::env::var(key) {
                if !v.trim().is_empty() {
                    out.push(Candidate::new(v, "env"));
                }
            }
        }

        for dir in self.installed_version_dirs() {
            if let Ok(Some(exe)) = interpreter_in(&dir) {
                out.push(Candidate::new(exe.path, "managed"));
            }
        }

        for name in ["python3", "python"] {
            out.push(Candidate::new(name, "system"));
        }
        if cfg!(windows) {
            out.push(Candidate::new("py", "system").with_args(["-3"]));
        }

        for path in system_locations() {
            out.push(Candidate::new(path.display().to_string(), "system"));
        }

        for path in uv_locations() {
            out.push(Candidate::new(path.display().to_string(), "uv"));
        }

        // 不能把我们自己的 venv 当基础解释器
        let venv = canonical_string(&self.paths.venv_dir());
        out.retain(|c| !canonical_string(Path::new(&c.program)).starts_with(&venv));
        out
    }

    // ------------------------------------------------------------ 安装

    fn installed_version_dirs(&self) -> Vec<PathBuf> {
        let dir = self.paths.pythons_dir();
        let Ok(entries) = std::fs::read_dir(&dir) else {
            return Vec::new();
        };
        let mut out: Vec<PathBuf> = entries
            .filter_map(|e| e.ok())
            .map(|e| e.path())
            .filter(|p| p.is_dir())
            .collect();
        out.sort();
        out
    }

    /// 从 python-build-standalone 下载并安装一个版本（如 `3.12` / `3.12.7`）。
    pub async fn install(&self, version: &str, bus: &EventBus) -> Result<String> {
        let version = version.trim();
        if version.is_empty() {
            bail!("请提供要安装的 python 版本，例如 3.12");
        }
        let triple = platform_triple().ok_or_else(|| anyhow!("当前平台不支持自动下载 python"))?;

        let dirs = self.installed_version_dirs();
        for dir in &dirs {
            let name = dir.file_name().map(|s| s.to_string_lossy().to_string());
            if let Some(name) = name {
                if name == version || name.starts_with(&format!("{version}.")) {
                    bus.warn("python", format!("python {name} 已经安装，跳过下载"));
                    return Ok(name);
                }
            }
        }

        bus.env("installing", format!("准备下载 python {version}"));
        let asset = self.find_asset(version, &triple, bus).await?;
        bus.info(
            "python",
            format!("下载 {} ({:.1} MB)", asset.name, asset.size as f64 / 1e6),
        );

        std::fs::create_dir_all(self.paths.pythons_dir()).ok();
        let tmp = self.paths.pythons_dir().join(".download.tar.gz");
        self.download(&asset.url, &tmp, asset.size, bus).await?;

        bus.info("python", format!("解压 {}…", asset.name));
        let dest = self.paths.pythons_dir().join(&asset.version);
        if dest.exists() {
            std::fs::remove_dir_all(&dest).ok();
        }
        let tmp_clone = tmp.clone();
        let dest_clone = dest.clone();
        tokio::task::spawn_blocking(move || extract_tarball(&tmp_clone, &dest_clone))
            .await
            .context("解压任务失败")??;
        std::fs::remove_file(&tmp).ok();

        let exe =
            interpreter_in(&dest)?.ok_or_else(|| anyhow!("解压后没有找到 python 可执行文件"))?;
        let probe = probe(&Candidate::new(exe.path.clone(), "managed"), PROBE_TIMEOUT)
            .await
            .ok_or_else(|| anyhow!("python {} 无法启动", exe.path))?;

        write_install_marker(&dest, &probe.version, &asset.name)?;
        self.invalidate_cache();
        bus.env("ready", format!("python {} 安装完成", probe.version));
        Ok(probe.version)
    }

    /// 删除应用内托管的某个版本。
    pub fn remove(&self, version: &str, bus: &EventBus) -> Result<()> {
        let mut removed = false;
        for dir in self.installed_version_dirs() {
            let name = dir
                .file_name()
                .map(|s| s.to_string_lossy().to_string())
                .unwrap_or_default();
            if name == version {
                std::fs::remove_dir_all(&dir).with_context(|| {
                    format!("删除 {} 失败（venv 可能正在使用它）", dir.display())
                })?;
                bus.info("python", format!("已删除 python {name}"));
                removed = true;
            }
        }
        if !removed {
            bail!("没有找到已安装的 python {version}");
        }
        if let Some(config) = self.configured() {
            if config.contains(version) {
                self.select(None)?;
                bus.warn("python", "被删除的版本是当前选择，已回退到系统 python");
            }
        }
        self.invalidate_cache();
        Ok(())
    }

    /// 可下载版本列表（GitHub release 里的 cpython asset）。
    pub async fn available_versions(&self, bus: &EventBus) -> Result<Vec<String>> {
        let triple = platform_triple().ok_or_else(|| anyhow!("当前平台不支持自动下载 python"))?;
        let assets = self.release_assets(bus).await?;
        let mut versions: Vec<String> = assets
            .iter()
            .filter(|a| a.name.contains(&triple) && a.name.contains("install_only"))
            .filter_map(|a| {
                let rest = a.name.strip_prefix("cpython-")?;
                let (version, _) = rest.split_once('+')?;
                parse_version(version).map(|_| version.to_string())
            })
            .collect();
        versions.sort_by_cached_key(|v| std::cmp::Reverse(version_key(v)));
        versions.dedup();
        Ok(versions)
    }

    async fn release_assets(&self, bus: &EventBus) -> Result<Vec<Asset>> {
        let repo = std::env::var("TTS_PBS_REPO").unwrap_or_else(|_| PBS_REPO.to_string());
        let tag = std::env::var("TTS_PBS_TAG").ok();
        let url = match tag {
            Some(tag) => format!("https://api.github.com/repos/{repo}/releases/tags/{tag}"),
            None => format!("https://api.github.com/repos/{repo}/releases/latest"),
        };
        let mut req = self.client.get(&url);
        if let Ok(token) = std::env::var("GITHUB_TOKEN") {
            req = req.bearer_auth(token);
        }
        let resp = req.send().await.map_err(|e| {
            bus.warn("python", format!("访问 GitHub 失败: {e}"));
            anyhow!("访问 GitHub 失败: {e}（可设置 GITHUB_TOKEN 或 TTS_PBS_TAG/TTS_PBS_REPO）")
        })?;
        if !resp.status().is_success() {
            bail!("GitHub API 返回 {}", resp.status());
        }
        #[derive(Deserialize)]
        struct Release {
            assets: Vec<ReleaseAsset>,
        }
        #[derive(Deserialize)]
        struct ReleaseAsset {
            name: String,
            browser_download_url: String,
            size: u64,
        }
        let release: Release = resp.json().await.context("解析 GitHub release 失败")?;
        Ok(release
            .assets
            .into_iter()
            .map(|a| Asset {
                version: a
                    .name
                    .strip_prefix("cpython-")
                    .and_then(|r| r.split_once('+').map(|(v, _)| v.to_string()))
                    .unwrap_or_default(),
                name: a.name,
                url: a.browser_download_url,
                size: a.size,
            })
            .collect())
    }

    async fn find_asset(&self, version: &str, triple: &str, bus: &EventBus) -> Result<Asset> {
        let assets = self.release_assets(bus).await?;
        let prefix = format!("cpython-{version}");
        let candidates: Vec<&Asset> = assets
            .iter()
            .filter(|a| {
                let matches_version = a.name.starts_with(&format!("{prefix}."))
                    || a.name.starts_with(&format!("{prefix}+"));
                matches_version
                    && a.name.contains(triple)
                    && a.name.contains("install_only")
                    && a.name.ends_with(".tar.gz")
            })
            .collect();

        let chosen = candidates
            .iter()
            .find(|a| !a.name.contains("stripped"))
            .or_else(|| candidates.first())
            .ok_or_else(|| anyhow!("没有找到 python {version} 的 {triple} 安装包，换个版本试试"))?;
        Ok((*chosen).clone())
    }

    /// 下载安装包：直连失败时按 `TTS_PBS_MIRROR` / 内置镜像重试。
    async fn download(&self, url: &str, dest: &Path, size: u64, bus: &EventBus) -> Result<()> {
        let mut candidates = vec![url.to_string()];
        if let Ok(mirror) = std::env::var("TTS_PBS_MIRROR") {
            let mirror = mirror.trim().to_string();
            if !mirror.is_empty() {
                candidates.push(with_mirror(&mirror, url));
            }
        }
        for mirror in DEFAULT_MIRRORS {
            candidates.push(with_mirror(mirror, url));
        }

        let mut last_err: Option<anyhow::Error> = None;
        for (idx, candidate) in candidates.iter().enumerate() {
            if idx > 0 {
                bus.warn("python", format!("直连失败，尝试镜像 {candidate}"));
            }
            match self.download_from(candidate, dest, size, bus).await {
                Ok(()) => return Ok(()),
                Err(err) => last_err = Some(err),
            }
        }
        Err(last_err.unwrap_or_else(|| anyhow!("下载失败")))
    }

    async fn download_from(&self, url: &str, dest: &Path, size: u64, bus: &EventBus) -> Result<()> {
        use tokio::io::AsyncWriteExt;
        let resp = self
            .client
            .get(url)
            .send()
            .await
            .with_context(|| format!("下载 {url} 失败"))?;
        if !resp.status().is_success() {
            bail!("下载失败: HTTP {}", resp.status());
        }
        let total = resp.content_length().unwrap_or(size).max(1);
        let mut file = tokio::fs::File::create(dest)
            .await
            .with_context(|| format!("创建 {} 失败", dest.display()))?;
        let mut resp = resp;
        let mut written = 0u64;
        let mut last_pct = 0i64;
        while let Some(chunk) = resp.chunk().await? {
            file.write_all(&chunk).await?;
            written += chunk.len() as u64;
            let pct = ((written as f64 / total as f64) * 100.0).round() as i64;
            if pct >= last_pct + 5 {
                last_pct = pct;
                bus.progress(
                    "python",
                    "download",
                    Some(pct as f64),
                    format!(
                        "下载中 {pct}%（{:.1}/{:.1} MB）",
                        written as f64 / 1e6,
                        total as f64 / 1e6
                    ),
                );
            }
        }
        file.flush().await?;
        bus.progress("python", "download", Some(100.0), "下载完成");
        Ok(())
    }
}

// ---------------------------------------------------------------- 内部类型

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
struct Settings {
    base: Option<String>,
}

#[derive(Debug, Clone)]
struct Candidate {
    program: String,
    args: Vec<String>,
    source: String,
}

impl Candidate {
    fn new(program: impl Into<String>, source: &str) -> Self {
        Self {
            program: program.into(),
            args: Vec::new(),
            source: source.to_string(),
        }
    }

    fn with_args<const N: usize>(mut self, args: [&str; N]) -> Self {
        self.args = args.iter().map(|s| s.to_string()).collect();
        self
    }
}

#[derive(Debug, Clone)]
struct ProbeResult {
    version: String,
    executable: String,
}

#[derive(Debug, Clone)]
struct Asset {
    version: String,
    name: String,
    url: String,
    size: u64,
}

fn source_label(source: &str) -> &'static str {
    match source {
        "managed" => "应用内置",
        "uv" => "uv 托管",
        "env" => "环境变量",
        _ => "系统",
    }
}

/// `https://github.com/...` + 镜像前缀 -> `https://mirror/https://github.com/...`
fn with_mirror(mirror: &str, url: &str) -> String {
    if mirror.contains("{url}") {
        return mirror.replace("{url}", url);
    }
    format!("{}/{}", mirror.trim_end_matches('/'), url)
}

fn toml_string(value: &str) -> String {
    let escaped = value.replace('\\', "\\\\").replace('"', "\\\"");
    format!("\"{escaped}\"")
}

fn canonical_string(path: &Path) -> String {
    let p = std::fs::canonicalize(path).unwrap_or_else(|_| path.to_path_buf());
    let s = p.display().to_string();
    if cfg!(windows) {
        s.to_lowercase()
    } else {
        s
    }
}

/// `3.12.7` -> (3, 12)
fn parse_version(v: &str) -> Option<(u32, u32)> {
    let clean: String = v
        .trim()
        .chars()
        .skip_while(|c| !c.is_ascii_digit())
        .collect();
    let mut parts = clean.split('.');
    let major = parts.next()?.parse().ok()?;
    let minor = parts.next().unwrap_or("0").parse().ok()?;
    Some((major, minor))
}

fn version_key(v: &str) -> Vec<u32> {
    v.split('.').map(|p| p.parse().unwrap_or(0)).collect()
}

/// 运行一次解释器，返回版本与真实可执行文件路径。
async fn probe(cand: &Candidate, timeout: Duration) -> Option<ProbeResult> {
    let script = "import sys;print('%d.%d.%d' % sys.version_info[:3]);print(sys.executable)";
    let mut cmd = Command::new(&cand.program);
    cmd.args(&cand.args).arg("-c").arg(script);
    let out = tokio::time::timeout(timeout, cmd.output())
        .await
        .ok()?
        .ok()?;
    if !out.status.success() {
        return None;
    }
    let text = String::from_utf8_lossy(&out.stdout);
    let mut lines = text.lines().map(str::trim).filter(|l| !l.is_empty());
    let version = lines.next()?.to_string();
    parse_version(&version)?;
    let executable = lines.next().unwrap_or(&cand.program).to_string();
    Some(ProbeResult {
        version,
        executable,
    })
}

struct FoundPython {
    path: String,
}

/// 在版本目录里找解释器。
fn interpreter_in(dir: &Path) -> Result<Option<FoundPython>> {
    let candidates = if cfg!(windows) {
        vec![
            dir.join("python.exe"),
            dir.join("install").join("python.exe"),
        ]
    } else {
        vec![
            dir.join("bin").join("python3"),
            dir.join("bin").join("python"),
        ]
    };
    for path in candidates {
        if path.is_file() {
            return Ok(Some(FoundPython {
                path: path.display().to_string(),
            }));
        }
    }
    Ok(None)
}

fn write_install_marker(dir: &Path, version: &str, asset: &str) -> Result<()> {
    let marker = dir.join(".tts-install.json");
    let payload = serde_json::json!({
        "version": version,
        "asset": asset,
        "installed_at": now_ms(),
    });
    std::fs::write(&marker, serde_json::to_vec_pretty(&payload)?).ok();
    Ok(())
}

fn dir_size(dir: &Path) -> u64 {
    let Ok(entries) = std::fs::read_dir(dir) else {
        return 0;
    };
    let mut total = 0;
    for entry in entries.flatten() {
        let path = entry.path();
        match entry.file_type() {
            Ok(ft) if ft.is_dir() => total += dir_size(&path),
            Ok(ft) if ft.is_file() => total += entry.metadata().map(|m| m.len()).unwrap_or(0),
            _ => {}
        }
    }
    total
}

fn extract_tarball(archive: &Path, dest: &Path) -> Result<()> {
    let file =
        std::fs::File::open(archive).with_context(|| format!("打开 {} 失败", archive.display()))?;
    let mut tar = tar::Archive::new(flate2::read::GzDecoder::new(file));
    tar.set_preserve_permissions(true);
    std::fs::create_dir_all(dest)?;
    for entry in tar.entries()? {
        let mut entry = entry?;
        let path = entry.path()?.to_path_buf();
        let Some(rel) = path.strip_prefix("python").ok() else {
            continue;
        };
        if rel.as_os_str().is_empty() {
            continue;
        }
        let target = dest.join(rel);
        if let Some(parent) = target.parent() {
            std::fs::create_dir_all(parent).ok();
        }
        entry
            .unpack(&target)
            .with_context(|| format!("解压 {} 失败", target.display()))?;
    }
    Ok(())
}

/// python-build-standalone 的平台标识。
pub fn platform_triple() -> Option<String> {
    let arch = std::env::consts::ARCH;
    let triple = match (std::env::consts::OS, arch) {
        ("windows", "x86_64") => "x86_64-pc-windows-msvc",
        ("windows", "aarch64") => "aarch64-pc-windows-msvc",
        ("linux", "x86_64") => "x86_64-unknown-linux-gnu",
        ("linux", "aarch64") => "aarch64-unknown-linux-gnu",
        ("macos", "x86_64") => "x86_64-apple-darwin",
        ("macos", "aarch64") => "aarch64-apple-darwin",
        _ => return None,
    };
    Some(triple.to_string())
}

/// Windows 上常见的 python 安装位置（PATH 里没有时兜底）。
fn system_locations() -> Vec<PathBuf> {
    let mut out = Vec::new();
    if cfg!(windows) {
        let mut roots: Vec<PathBuf> = Vec::new();
        for key in ["LOCALAPPDATA", "PROGRAMFILES", "PROGRAMFILES(X86)"] {
            if let Ok(v) = std::env::var(key) {
                roots.push(PathBuf::from(v));
            }
        }
        if let Ok(home) = std::env::var("USERPROFILE") {
            roots.push(
                PathBuf::from(&home)
                    .join(".pyenv")
                    .join("pyenv-win")
                    .join("shims"),
            );
            roots.push(PathBuf::from(&home).join("scoop").join("shims"));
        }
        for root in roots {
            let subdirs = [root.join("Programs").join("Python"), root.join("Python")];
            for sub in subdirs {
                collect_python_exes(&sub, &mut out);
            }
        }
    } else {
        for dir in ["/usr/bin", "/usr/local/bin", "/opt/homebrew/bin"] {
            let dir = PathBuf::from(dir);
            let Ok(entries) = std::fs::read_dir(&dir) else {
                continue;
            };
            for entry in entries.flatten() {
                let name = entry.file_name().to_string_lossy().to_string();
                if name.starts_with("python3") && name.len() <= 10 {
                    out.push(entry.path());
                }
            }
        }
    }
    out.sort();
    out.dedup();
    out
}

fn collect_python_exes(root: &Path, out: &mut Vec<PathBuf>) {
    if !root.is_dir() {
        return;
    }
    let Ok(entries) = std::fs::read_dir(root) else {
        return;
    };
    for entry in entries.flatten() {
        let path = entry.path();
        if path.is_dir() {
            let exe = path.join("python.exe");
            if exe.is_file() {
                out.push(exe);
            }
        } else if path.file_name().map(|n| n == "python.exe").unwrap_or(false) {
            out.push(path);
        }
    }
}

/// uv 托管的 python（`~/.local/share/uv/python/cpython-3.12.7-.../bin/python3`）。
fn uv_locations() -> Vec<PathBuf> {
    let mut roots: Vec<PathBuf> = Vec::new();
    if let Ok(dir) = std::env::var("UV_PYTHON_INSTALL_DIR") {
        roots.push(PathBuf::from(dir));
    }
    if let Some(data) = dirs::data_dir() {
        roots.push(data.join("uv").join("python"));
    }
    if let Some(home) = dirs::home_dir() {
        roots.push(home.join(".local").join("share").join("uv").join("python"));
        roots.push(
            home.join("AppData")
                .join("Roaming")
                .join("uv")
                .join("python"),
        );
    }
    let mut out = Vec::new();
    for root in roots {
        let Ok(entries) = std::fs::read_dir(&root) else {
            continue;
        };
        for entry in entries.flatten() {
            if let Ok(Some(found)) = interpreter_in(&entry.path()) {
                out.push(PathBuf::from(found.path));
            }
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_python_versions() {
        assert_eq!(parse_version("3.12.7"), Some((3, 12)));
        assert_eq!(parse_version("Python 3.11"), Some((3, 11)));
        assert_eq!(parse_version("2.7.18"), Some((2, 7)));
        assert_eq!(parse_version("nope"), None);
    }

    #[test]
    fn version_ordering_prefers_newest() {
        let mut v = vec!["3.9.18", "3.12.7", "3.11.10"];
        v.sort_by_cached_key(|s| std::cmp::Reverse(version_key(s)));
        assert_eq!(v, vec!["3.12.7", "3.11.10", "3.9.18"]);
    }

    #[test]
    fn platform_is_known_for_common_targets() {
        let triple = platform_triple();
        assert!(
            triple.is_some(),
            "开发平台应当被识别: {:?}",
            std::env::consts::OS
        );
        assert!(triple.unwrap().contains('-'));
    }

    #[test]
    fn mirror_prefix_builds_proxy_url() {
        assert_eq!(
            with_mirror("https://ghproxy.net/", "https://github.com/a/b.tar.gz"),
            "https://ghproxy.net/https://github.com/a/b.tar.gz"
        );
        assert_eq!(
            with_mirror("https://m/{url}/x", "https://github.com/a"),
            "https://m/https://github.com/a/x"
        );
    }

    #[test]
    fn extracts_tarball_with_python_prefix() {
        use std::io::Write;
        let root = std::env::temp_dir().join(format!("tts-py-extract-{}", uuid::Uuid::new_v4()));
        std::fs::create_dir_all(&root).unwrap();
        let archive = root.join("python.tar.gz");
        {
            let file = std::fs::File::create(&archive).unwrap();
            let encoder = flate2::write::GzEncoder::new(file, flate2::Compression::fast());
            let mut builder = tar::Builder::new(encoder);
            let payload = b"#!/usr/bin/env python3\n";
            let mut header = tar::Header::new_gnu();
            header.set_size(payload.len() as u64);
            header.set_mode(0o755);
            header.set_cksum();
            builder
                .append_data(&mut header, "python/bin/python3", &payload[..])
                .unwrap();
            let mut header = tar::Header::new_gnu();
            header.set_size(2);
            header.set_mode(0o644);
            header.set_cksum();
            builder
                .append_data(&mut header, "python/README", &b"ok"[..])
                .unwrap();
            builder
                .into_inner()
                .unwrap()
                .finish()
                .unwrap()
                .flush()
                .unwrap();
        }

        let dest = root.join("out");
        extract_tarball(&archive, &dest).unwrap();
        assert!(dest.join("bin").join("python3").is_file());
        assert!(dest.join("README").is_file());
        assert!(interpreter_in(&dest).unwrap().is_some());
        std::fs::remove_dir_all(&root).ok();
    }

    #[test]
    fn toml_string_escapes_backslashes() {
        assert_eq!(
            toml_string(r"C:\Python\python.exe"),
            r#""C:\\Python\\python.exe""#
        );
    }
}
