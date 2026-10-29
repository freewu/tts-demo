//! 门面：模型列表 / 环境准备 / 模型切换 / 合成。

use std::collections::{HashMap, HashSet};
use std::sync::{Arc, Mutex, Weak};

use anyhow::{anyhow, bail, Result};
use serde::{Deserialize, Serialize};
use tokio::sync::Mutex as AsyncMutex;

use crate::assets;
use crate::env::PythonEnv;
use crate::events::{Event, EventBus, ProgressBytes};
use crate::hub::{HfClient, RepoInfo};
use crate::models::{Catalog, ModelSpec};
use crate::paths::Paths;
use crate::python::{PythonManager, PythonReport};
use crate::worker::{SynthOptions, SynthResult, Worker};

fn now_ms() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_millis() as u64)
        .unwrap_or(0)
}

/// 人读的字节数（1.2 GiB 这种）。
pub fn human_bytes(n: u64) -> String {
    const UNITS: [&str; 5] = ["B", "KiB", "MiB", "GiB", "TiB"];
    let mut value = n as f64;
    let mut idx = 0;
    while value >= 1024.0 && idx < UNITS.len() - 1 {
        value /= 1024.0;
        idx += 1;
    }
    if idx == 0 {
        format!("{} {}", n, UNITS[idx])
    } else {
        format!("{value:.1} {}", UNITS[idx])
    }
}

/// worker 上报的实时进度（下载 / 加载），只在内存里。
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProgressState {
    pub stage: String,
    #[serde(default)]
    pub percent: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub message: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub bytes: Option<ProgressBytes>,
    pub updated_at: u64,
}

/// 权重下载状态：磁盘扫描 + 完成标记合成出来的结论。
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WeightsStatus {
    /// missing | partial | downloading | ready
    pub state: String,
    pub downloaded_bytes: u64,
    pub total_bytes: u64,
    pub files_done: u32,
    pub files_total: u32,
    /// 当前正在下的文件，以及它自己的进度（“3/12 · model-00001 · 42%”）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub file: Option<String>,
    #[serde(default)]
    pub file_bytes: u64,
    #[serde(default)]
    pub file_total_bytes: u64,
    #[serde(default)]
    pub percent: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub message: Option<String>,
    pub updated_at: u64,
}

impl WeightsStatus {
    pub fn ready(&self) -> bool {
        self.state == "ready"
    }

    /// 「已下载 1.2 GiB / 2.8 GiB（42%）」这类描述，出错时给用户看。
    pub fn describe(&self) -> String {
        if self.ready() {
            return format!("权重已就绪（{}）", human_bytes(self.downloaded_bytes));
        }
        if self.state == "missing" {
            return match self.total_bytes {
                0 => "权重尚未下载".to_string(),
                total => format!("权重尚未下载（约 {}）", human_bytes(total)),
            };
        }
        let mut text = match self.total_bytes {
            0 => format!("已下载 {}", human_bytes(self.downloaded_bytes)),
            total => format!(
                "已下载 {} / {}",
                human_bytes(self.downloaded_bytes),
                human_bytes(total)
            ),
        };
        if let Some(percent) = self.percent {
            text.push_str(&format!("（{percent:.0}%）"));
        }
        if let Some(msg) = &self.message {
            text.push_str(&format!("，{msg}"));
        }
        text
    }
}

/// 模型还没准备好（权重没下完 / 依赖没装），对应 HTTP 409。
#[derive(Debug)]
pub struct NotReady {
    pub model: String,
    pub message: String,
}

impl std::fmt::Display for NotReady {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.message)
    }
}

impl std::error::Error for NotReady {}

/// 下载完成标记（写在 `$TTS_HOME/models/state/<id>/ready.json`）。
#[derive(Debug, Clone, Serialize, Deserialize)]
struct ReadyMarker {
    repo: String,
    #[serde(default)]
    revision: Option<String>,
    #[serde(default)]
    bytes: u64,
    #[serde(default)]
    files: u32,
    at: u64,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ModelRuntime {
    /// idle | preparing | ready | running | error
    pub state: String,
    pub message: Option<String>,
    pub updated_at: u64,
    pub voices: Vec<String>,
    /// 实时进度（下载 / 加载），没有就是 None。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub progress: Option<ProgressState>,
}

impl Default for ModelRuntime {
    fn default() -> Self {
        Self {
            state: "idle".into(),
            message: None,
            updated_at: now_ms(),
            voices: Vec::new(),
            progress: None,
        }
    }
}

impl ModelRuntime {
    /// 正在下载权重（UI 据此显示进行中的进度条）。
    pub fn downloading(&self) -> Option<&ProgressState> {
        self.progress.as_ref().filter(|p| p.stage == "download")
    }
}

#[derive(Debug, Clone, Serialize)]
pub struct ModelInfo {
    #[serde(flatten)]
    pub spec: ModelSpec,
    pub runtime: ModelRuntime,
    pub active: bool,
    pub installed: bool,
    /// 兼容旧字段：等价于 `weights.state == "ready"`。
    pub weights_cached: bool,
    /// 权重下载状态（含进度），UI 用它画进度条、决定能不能激活。
    pub weights: WeightsStatus,
    pub hub: Option<RepoInfo>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct SynthRequest {
    pub model: String,
    pub text: String,
    #[serde(default)]
    pub voice: Option<String>,
    #[serde(default = "default_speed")]
    pub speed: f32,
    #[serde(default)]
    pub extra: Option<serde_json::Value>,
}

fn default_speed() -> f32 {
    1.0
}

#[derive(Debug, Clone, Serialize)]
pub struct SynthResponse {
    pub model: String,
    pub voice: Option<String>,
    pub audio_path: String,
    pub audio_url: String,
    pub sample_rate: u32,
    pub duration_ms: u64,
    pub meta: serde_json::Value,
}

/// 离开作用域时把模型从「正在准备」集合里摘掉。
struct PrepareGuard<'a> {
    set: &'a Mutex<HashSet<String>>,
    id: String,
}

impl Drop for PrepareGuard<'_> {
    fn drop(&mut self) {
        if let Ok(mut set) = self.set.lock() {
            set.remove(&self.id);
        }
    }
}

pub struct Core {
    pub paths: Paths,
    pub catalog: Catalog,
    pub env: PythonEnv,
    pub python: PythonManager,
    pub events: EventBus,
    pub hub: HfClient,
    workers: AsyncMutex<HashMap<String, Arc<Worker>>>,
    runtime: Mutex<HashMap<String, ModelRuntime>>,
    hub_cache: AsyncMutex<HashMap<String, RepoInfo>>,
    /// 已启用的模型（可同时有多个，合成页在它们之间切换）。
    active: Mutex<Vec<String>>,
    /// 串行化 python 依赖安装，避免并发 pip 打架。
    install_lock: AsyncMutex<()>,
    /// 正在准备的模型（防止重复点击触发两份下载）。
    preparing: Mutex<HashSet<String>>,
}

impl Core {
    pub async fn init() -> Result<Arc<Self>> {
        Self::init_with(None).await
    }

    pub async fn init_with(root: Option<std::path::PathBuf>) -> Result<Arc<Self>> {
        let paths = match root {
            Some(root) => Paths::with_root(root)?,
            None => Paths::resolve()?,
        };
        let _ = assets::ensure_python_assets(&paths);

        // 首次运行把默认清单复制到用户目录，方便编辑
        if !paths.config_file().exists() {
            std::fs::write(paths.config_file(), crate::models::DEFAULT_CATALOG).ok();
        }

        let catalog = Catalog::load(&paths)?;
        let python_dir = assets::resolve_python_dir(&paths);
        let env = PythonEnv::new(python_dir, paths.venv_dir());
        let python = PythonManager::new(paths.clone());
        // 应用内选择的基础解释器优先于系统自动探测
        let selected = python.selected();
        env.set_base(selected.clone());
        let events = EventBus::default();

        events.info("core", format!("数据目录：{}", paths.root.display()));
        events.info(
            "core",
            format!("模型清单来源：{}", catalog.sources().join(" -> ")),
        );
        match &selected {
            Some(base) => events.info(
                "core",
                format!("基础解释器（应用选择）：{}", base.display()),
            ),
            None => events.info("core", "基础解释器：自动探测系统 python"),
        }

        let core = Arc::new(Self {
            paths,
            catalog,
            env,
            python,
            events,
            hub: HfClient::new(),
            workers: AsyncMutex::new(HashMap::new()),
            runtime: Mutex::new(HashMap::new()),
            hub_cache: AsyncMutex::new(HashMap::new()),
            active: Mutex::new(Vec::new()),
            install_lock: AsyncMutex::new(()),
            preparing: Mutex::new(HashSet::new()),
        });

        // 订阅事件总线：把 worker 上报的进度写进 runtime，并把结束态清干净
        {
            let weak: Weak<Self> = Arc::downgrade(&core);
            let mut rx = core.events.subscribe();
            tokio::spawn(async move {
                loop {
                    match rx.recv().await {
                        Ok(Event::Progress {
                            source,
                            stage,
                            percent,
                            message,
                            bytes,
                            ts,
                        }) => {
                            let Some(core) = weak.upgrade() else { break };
                            core.note_progress(&source, &stage, percent, message, bytes, ts);
                        }
                        Ok(Event::Status { model, state, .. }) => {
                            let Some(core) = weak.upgrade() else { break };
                            if matches!(state.as_str(), "ready" | "error" | "idle") {
                                core.clear_progress(&model);
                            }
                        }
                        Ok(_) => {}
                        // 订阅者跟不上时只丢事件，不能退出循环
                        Err(tokio::sync::broadcast::error::RecvError::Lagged(_)) => continue,
                        Err(_) => break,
                    }
                }
            });
        }

        // 后台预热 Hub 元数据，避免首次 /api/models 被网络阻塞
        // （离线/测试环境设 TTS_NO_PREWARM=1 可以跳过，否则 DNS 兜底要等十几秒）
        let prewarm = std::env::var("TTS_NO_PREWARM").is_err();
        if prewarm {
            let core = core.clone();
            tokio::spawn(async move {
                let repos: Vec<String> = core
                    .catalog
                    .all()
                    .iter()
                    .filter(|s| s.probe && !s.repo.trim().is_empty())
                    .map(|s| s.repo.clone())
                    .collect();
                for repo in repos {
                    let info = core.hub_info(&repo, true).await;
                    if let Some(info) = info {
                        if info.exists {
                            core.events.info(
                                "hub",
                                format!(
                                    "{} 可达：{} 个文件，{}（端点 {}）",
                                    repo,
                                    info.files.len(),
                                    info.structure_hint(),
                                    info.endpoint
                                ),
                            );
                        } else {
                            core.events.warn(
                                "hub",
                                format!(
                                    "{} 探测失败：{}（端点 {}；可用 HF_ENDPOINT 指定镜像）",
                                    repo,
                                    info.error.unwrap_or_else(|| "未知原因".into()),
                                    info.endpoint
                                ),
                            );
                        }
                    }
                }
            });
        }

        Ok(core)
    }

    pub fn spec(&self, id: &str) -> Result<&ModelSpec> {
        self.catalog
            .get(id)
            .ok_or_else(|| anyhow!("未知模型: {id}"))
    }

    fn set_state(&self, id: &str, state: &str, message: Option<String>) {
        {
            let mut map = self.runtime.lock().unwrap();
            let entry = map.entry(id.to_string()).or_default();
            entry.state = state.to_string();
            entry.message = message.clone();
            entry.updated_at = now_ms();
        }
        self.events.status(id, state, message);
    }

    pub fn state_of(&self, id: &str) -> ModelRuntime {
        self.runtime
            .lock()
            .unwrap()
            .get(id)
            .cloned()
            .unwrap_or_default()
    }

    /// 已启用的模型（按启用顺序）。
    pub fn active_models(&self) -> Vec<String> {
        self.active.lock().unwrap().clone()
    }

    /// 第一个启用的模型，给「当前用哪个」的旧调用方。
    pub fn active_model(&self) -> Option<String> {
        self.active.lock().unwrap().first().cloned()
    }

    pub fn is_active(&self, id: &str) -> bool {
        self.active.lock().unwrap().iter().any(|a| a == id)
    }

    // -------------------------------------------------------- python 版本管理

    /// 解释器清单 + 已托管版本（`refresh` 会重新探测）。
    pub async fn python_report(&self, refresh: bool) -> PythonReport {
        self.python.report(refresh).await
    }

    /// 可下载的版本列表（走 GitHub，可能较慢或失败）。
    pub async fn python_available_versions(&self) -> Result<Vec<String>> {
        self.python.available_versions(&self.events).await
    }

    /// 下载并安装一个由应用托管的 python 版本。
    pub async fn python_install(&self, version: &str) -> Result<String> {
        let installed = self.python.install(version, &self.events).await?;
        Ok(installed)
    }

    /// 删除某个托管版本。
    pub fn python_remove(&self, version: &str) -> Result<()> {
        self.python.remove(version, &self.events)?;
        self.env.set_base(self.python.selected());
        Ok(())
    }

    /// 切换基础解释器；`None` 表示回到系统自动探测。
    pub fn python_select(&self, base: Option<&str>) -> Result<()> {
        let path = match base.map(str::trim).filter(|p| !p.is_empty()) {
            Some(raw) => {
                let path = std::path::PathBuf::from(raw);
                if !path.is_file() {
                    bail!("解释器不存在：{}", path.display());
                }
                Some(path)
            }
            None => None,
        };
        self.python.select(path.as_deref())?;
        self.env.set_base(path.clone());
        match &path {
            Some(p) => self
                .events
                .info("python", format!("已切换基础解释器为 {}", p.display())),
            None => self.events.info("python", "已切换为自动探测系统 python"),
        }
        if self.env.base_mismatch() {
            self.events
                .warn("python", "venv 仍由旧解释器创建，如需生效请重建虚拟环境");
        }
        Ok(())
    }

    /// 用当前基础解释器重建 venv 并重装 worker。
    pub async fn python_recreate(&self, extras: &[String]) -> Result<()> {
        let _guard = self.install_lock.lock().await;
        self.deactivate_all().await;
        self.env.recreate_venv(&self.events).await?;
        self.env.install(&self.events, extras).await
    }

    pub async fn env_status(&self) -> crate::env::EnvStatus {
        let tool = PythonEnv::detect_uv().await.map(|_| "uv".to_string());
        self.env.status(tool.as_deref()).await
    }

    // -------------------------------------------------------- 权重下载状态

    /// 权重是否已完整下载：只认「完成标记 + 缓存目录还在」。
    /// 之前的实现只看缓存目录是否存在，导致下到一半也能激活。
    pub fn weights_cached(&self, spec: &ModelSpec) -> bool {
        self.weights_status(spec, None, 0).ready()
    }

    /// 模型直接指向本地权重目录时不用下载。
    fn local_dir(&self, spec: &ModelSpec) -> Option<String> {
        spec.options_json()
            .get("local_dir")
            .and_then(|v| v.as_str())
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
    }

    fn marker(&self, spec: &ModelSpec) -> Option<ReadyMarker> {
        if spec.repo.trim().is_empty() {
            return None;
        }
        let dir = spec.repo_cache_dir()?;
        if !self.paths.hf_home().join(dir).exists() {
            return None;
        }
        let raw = std::fs::read_to_string(self.paths.model_ready_marker(&spec.id)).ok()?;
        let marker: ReadyMarker = serde_json::from_str(&raw).ok()?;
        (marker.repo == spec.repo).then_some(marker)
    }

    fn write_marker(&self, spec: &ModelSpec, bytes: u64, files: u32) {
        let marker = ReadyMarker {
            repo: spec.repo.clone(),
            revision: spec
                .options_json()
                .get("revision")
                .and_then(|v| v.as_str())
                .map(str::to_string),
            bytes,
            files,
            at: now_ms(),
        };
        let path = self.paths.model_ready_marker(&spec.id);
        if let Some(parent) = path.parent() {
            let _ = std::fs::create_dir_all(parent);
        }
        match serde_json::to_string_pretty(&marker) {
            Ok(raw) => {
                if let Err(err) = std::fs::write(&path, raw) {
                    self.events
                        .warn(&spec.id, format!("写入就绪标记失败：{err}"));
                }
            }
            Err(err) => self
                .events
                .warn(&spec.id, format!("序列化就绪标记失败：{err}")),
        }
    }

    fn remove_marker(&self, id: &str) {
        let _ = std::fs::remove_file(self.paths.model_ready_marker(id));
    }

    /// 扫描 HF 缓存：已下载字节（含 `.incomplete` 半截文件）与文件数。
    pub fn cache_bytes(&self, spec: &ModelSpec) -> (u64, u32) {
        let Some(dir) = spec.repo_cache_dir() else {
            return (0, 0);
        };
        let root = self.paths.hf_home().join(dir);
        let mut bytes = 0u64;
        if let Ok(entries) = std::fs::read_dir(root.join("blobs")) {
            for entry in entries.flatten() {
                if let Ok(meta) = entry.metadata() {
                    bytes += meta.len();
                }
            }
        }
        let mut files = 0u32;
        if let Ok(entries) = std::fs::read_dir(root.join("snapshots")) {
            for rev in entries.flatten() {
                if let Ok(inner) = std::fs::read_dir(rev.path()) {
                    files += inner.flatten().count() as u32;
                }
            }
        }
        (bytes, files)
    }

    /// 合成权重状态：完成标记 > 实时进度 > 磁盘扫描。
    pub fn weights_status(
        &self,
        spec: &ModelSpec,
        live: Option<&ProgressState>,
        hub_total: u64,
    ) -> WeightsStatus {
        if spec.repo.trim().is_empty() {
            return WeightsStatus {
                state: "ready".into(),
                percent: Some(100.0),
                message: Some("无需下载权重".into()),
                updated_at: now_ms(),
                ..Default::default()
            };
        }

        let (disk_bytes, disk_files) = self.cache_bytes(spec);
        if let Some(dir) = self.local_dir(spec) {
            return WeightsStatus {
                state: "ready".into(),
                downloaded_bytes: disk_bytes,
                total_bytes: disk_bytes,
                files_done: disk_files,
                files_total: disk_files,
                percent: Some(100.0),
                message: Some(format!("使用本地权重目录 {dir}")),
                updated_at: now_ms(),
                ..Default::default()
            };
        }
        if let Some(marker) = self.marker(spec) {
            let bytes = disk_bytes.max(marker.bytes);
            let files = disk_files.max(marker.files);
            return WeightsStatus {
                state: "ready".into(),
                downloaded_bytes: bytes,
                total_bytes: bytes,
                files_done: files,
                files_total: files,
                percent: Some(100.0),
                message: Some("权重已就绪".into()),
                updated_at: marker.at,
                ..Default::default()
            };
        }

        let live_bytes = live.and_then(|p| p.bytes.as_ref());
        let downloaded = disk_bytes.max(live_bytes.map(|b| b.done).unwrap_or(0));
        // 体积优先信实时进度，其次信 Hub 元数据；都没有就显示“体积未知”
        let total = live_bytes
            .map(|b| b.total)
            .filter(|t| *t > 0)
            .unwrap_or(hub_total);
        let downloading = live.is_some();
        WeightsStatus {
            state: if downloading {
                "downloading".into()
            } else if downloaded > 0 {
                "partial".into()
            } else {
                "missing".into()
            },
            downloaded_bytes: downloaded,
            total_bytes: total,
            files_done: live_bytes
                .map(|b| b.files_done)
                .unwrap_or(0)
                .max(disk_files),
            files_total: live_bytes.map(|b| b.files_total).unwrap_or(0),
            file: live_bytes.and_then(|b| b.file.clone()),
            file_bytes: live_bytes.map(|b| b.file_done).unwrap_or(0),
            file_total_bytes: live_bytes.map(|b| b.file_total).unwrap_or(0),
            percent: (total > 0).then(|| (downloaded as f64 / total as f64 * 100.0).min(100.0)),
            message: live.and_then(|p| p.message.clone()),
            updated_at: now_ms(),
        }
    }

    fn note_progress(
        &self,
        source: &str,
        stage: &str,
        percent: Option<f64>,
        message: String,
        bytes: Option<ProgressBytes>,
        ts: u64,
    ) {
        if !matches!(stage, "download" | "load") {
            return;
        }
        let mut map = self.runtime.lock().unwrap();
        let entry = map.entry(source.to_string()).or_default();
        entry.progress = Some(ProgressState {
            stage: stage.to_string(),
            percent,
            message: (!message.is_empty()).then_some(message),
            bytes,
            updated_at: ts,
        });
        entry.updated_at = ts;
    }

    fn clear_progress(&self, id: &str) {
        if let Ok(mut map) = self.runtime.lock() {
            if let Some(entry) = map.get_mut(id) {
                entry.progress = None;
            }
        }
    }

    fn extras_ready(&self, status: &crate::env::EnvStatus, spec: &ModelSpec) -> bool {
        if !status.ready {
            return false;
        }
        spec.extras.iter().all(|need| status.extras.contains(need))
    }

    /// 探测（并缓存）Hub 元数据。
    pub async fn hub_info(&self, repo: &str, refresh: bool) -> Option<RepoInfo> {
        if repo.trim().is_empty() {
            return None;
        }
        if !refresh {
            // 只读缓存：列表接口不应该被网络阻塞，预热由后台任务完成
            let cached = self.hub_cache.lock().await.get(repo).cloned();
            return cached;
        }
        let info = match self.hub.model_info(repo).await {
            Ok(info) => info,
            Err(err) => RepoInfo::failure(repo, &self.hub.endpoint(), err.to_string()),
        };
        self.hub_cache
            .lock()
            .await
            .insert(repo.to_string(), info.clone());
        Some(info)
    }

    pub async fn models(&self, refresh_hub: bool) -> Vec<ModelInfo> {
        let status = self.env_status().await;
        let mut out = Vec::new();
        for spec in self.catalog.all() {
            let hub = if spec.probe {
                self.hub_info(&spec.repo, refresh_hub).await
            } else {
                None
            };
            let mut runtime = self.state_of(&spec.id);
            if let Some(worker) = self.workers.lock().await.get(&spec.id) {
                if worker.is_alive() {
                    let snap = worker.snapshot();
                    runtime.state = if snap.ready {
                        "running".into()
                    } else {
                        "preparing".into()
                    };
                    runtime.voices = snap.voices.clone();
                }
            }
            let weights = self.weights_status(
                spec,
                runtime.downloading(),
                hub.as_ref().map(|h| h.total_bytes).unwrap_or(0),
            );
            let weights_cached = weights.ready();
            out.push(ModelInfo {
                installed: self.extras_ready(&status, spec) && weights_cached,
                weights_cached,
                weights,
                active: self.is_active(&spec.id),
                runtime,
                hub,
                spec: spec.clone(),
            });
        }
        out
    }

    pub async fn model(&self, id: &str) -> Result<ModelInfo> {
        self.models(false)
            .await
            .into_iter()
            .find(|m| m.spec.id == id)
            .ok_or_else(|| anyhow!("未知模型: {id}"))
    }

    /// 安装 python 依赖（可选指定模型的 extras）。
    pub async fn setup_env(&self, model_id: Option<&str>) -> Result<()> {
        // 同一个 venv 不能并发 pip，只能排队；排队时给条日志，否则用户会以为卡住了
        let _guard = match self.install_lock.try_lock() {
            Ok(guard) => guard,
            Err(_) => {
                self.events.env(
                    "waiting",
                    "另一个安装任务正在跑（同一个 venv 不能并发安装），排队等待…",
                );
                self.install_lock.lock().await
            }
        };
        let extras = match model_id {
            Some(id) => self.spec(id)?.extras().to_vec(),
            None => {
                // 安装所有模型需要的 extras（去重）
                let mut all: Vec<String> = Vec::new();
                for spec in self.catalog.all() {
                    for extra in spec.extras() {
                        if !all.contains(extra) {
                            all.push(extra.clone());
                        }
                    }
                }
                all
            }
        };
        self.events.env(
            "installing",
            format!("准备 python 环境（extras: {:?}）", extras),
        );
        let result = self.env.install(&self.events, &extras).await;
        match &result {
            Ok(()) => self.events.env("ready", "python 环境准备完成"),
            Err(err) => self
                .events
                .env("error", format!("python 环境准备失败: {err}")),
        }
        result
    }

    /// 准备一个模型：安装依赖 + 可选地预下载权重。
    pub async fn prepare(&self, id: &str) -> Result<()> {
        let spec = self.spec(id)?.clone();
        {
            let mut set = self.preparing.lock().unwrap();
            if !set.insert(id.to_string()) {
                bail!("{id} 正在准备中，进度见「日志」");
            }
        }
        let _guard = PrepareGuard {
            set: &self.preparing,
            id: id.to_string(),
        };

        self.clear_progress(id);
        self.set_state(id, "preparing", Some("开始准备".into()));

        if let Err(err) = self.setup_env(Some(id)).await {
            let msg = format!("依赖安装失败: {err}");
            self.set_state(id, "error", Some(msg.clone()));
            return Err(anyhow!(msg));
        }

        if spec.repo.trim().is_empty() {
            self.set_state(id, "ready", Some("无需下载权重".into()));
            return Ok(());
        }

        if self.weights_cached(&spec) {
            let (bytes, _) = self.cache_bytes(&spec);
            self.set_state(
                id,
                "ready",
                Some(format!("依赖已就绪，权重已下载（{}）", human_bytes(bytes))),
            );
            return Ok(());
        }

        if spec.probe {
            if let Some(info) = self.hub_info(&spec.repo, true).await {
                if info.exists {
                    self.events.info(
                        id,
                        format!(
                            "Hub 仓库可达：{}（{}，{} 个文件，{}，端点 {}）",
                            spec.repo,
                            info.pipeline_tag
                                .clone()
                                .unwrap_or_else(|| "未知任务".into()),
                            info.files.len(),
                            info.structure_hint(),
                            info.endpoint
                        ),
                    );
                } else {
                    self.events.warn(
                        id,
                        format!(
                            "Hub 探测失败：{}（端点 {}；可用 HF_ENDPOINT 指定镜像）",
                            info.error.unwrap_or_else(|| "未知原因".into()),
                            info.endpoint
                        ),
                    );
                }
            }
        }

        // 用 worker 的 prefetch 命令下载权重，成功后立即退出释放内存
        self.set_state(id, "preparing", Some("下载权重".into()));
        let worker = match Worker::spawn(
            &spec,
            &self.env,
            &self.paths,
            self.events.clone(),
            Some(self.hub.endpoint()),
        )
        .await
        {
            Ok(w) => w,
            Err(err) => {
                let msg = format!("启动 worker 失败: {err}");
                self.set_state(id, "error", Some(msg.clone()));
                return Err(anyhow!(msg));
            }
        };
        let result = worker.prefetch().await;
        worker.shutdown().await;

        match result {
            Ok(_) => {
                let (bytes, files) = self.cache_bytes(&spec);
                self.write_marker(&spec, bytes, files);
                self.clear_progress(id);
                self.set_state(
                    id,
                    "ready",
                    Some(format!("权重就绪（{}）", human_bytes(bytes))),
                );
                Ok(())
            }
            Err(err) => {
                self.remove_marker(id);
                let msg = format!("权重准备失败: {err}");
                self.set_state(id, "error", Some(msg.clone()));
                Err(anyhow!(msg))
            }
        }
    }

    /// 启用一个模型：加载它的 worker。已启用的模型互不影响，可以同时开着。
    pub async fn activate(&self, id: &str) -> Result<ModelRuntime> {
        if self.is_active(id) {
            if let Some(worker) = self.workers.lock().await.get(id) {
                if worker.is_alive() && worker.snapshot().ready {
                    return Ok(self.state_of(id));
                }
            }
        }

        let spec = self.spec(id)?.clone();

        // 权重没下载完就不许激活：否则 worker 会在 load 阶段偷偷下载，
        // 用户看不到进度，失败信息也难懂。
        // 这里不探测 Hub：激活路径不该被网络拖住，体积信息用缓存里的那份
        let live = self.state_of(id).progress;
        let weights =
            self.weights_status(&spec, live.as_ref().filter(|p| p.stage == "download"), 0);
        if !weights.ready() {
            return Err(anyhow::Error::new(NotReady {
                model: spec.id.clone(),
                message: format!(
                    "{} 还不能激活：{}。先在「模型」页点「{}」把权重下完。",
                    spec.name,
                    weights.describe(),
                    if weights.state == "partial" {
                        "继续下载"
                    } else {
                        "下载"
                    }
                ),
            }));
        }

        // 依赖也必须先准备好：worker 需要 venv 里的 python，缺了只会报
        // 「python 环境未就绪」，不如在这里一次说清楚该点哪儿。
        let env = self.env_status().await;
        if !self.extras_ready(&env, &spec) {
            let missing: Vec<&str> = spec
                .extras
                .iter()
                .map(String::as_str)
                .filter(|e| !env.extras.iter().any(|have| have == e))
                .collect();
            return Err(anyhow::Error::new(NotReady {
                model: spec.id.clone(),
                message: if !env.ready {
                    format!(
                        "{} 还不能激活：python 环境还没准备好，先在「模型」页点「下载」（会顺手建 venv 并装依赖）。",
                        spec.name
                    )
                } else {
                    format!(
                        "{} 还不能激活：缺少 python 依赖 {:?}，先在「模型」页点「下载」。",
                        spec.name, missing
                    )
                },
            }));
        }

        self.set_state(id, "preparing", Some("加载模型".into()));
        let worker = match Worker::spawn(
            &spec,
            &self.env,
            &self.paths,
            self.events.clone(),
            Some(self.hub.endpoint()),
        )
        .await
        {
            Ok(w) => w,
            Err(err) => {
                let msg = format!("启动 worker 失败: {err}");
                self.set_state(id, "error", Some(msg.clone()));
                return Err(anyhow!(msg));
            }
        };

        match worker.load().await {
            Ok(value) => {
                let voices = value
                    .get("voices")
                    .and_then(|v| v.as_array())
                    .map(|arr| {
                        arr.iter()
                            .filter_map(|v| v.as_str().map(str::to_string))
                            .collect::<Vec<_>>()
                    })
                    .unwrap_or_default();
                {
                    let mut map = self.runtime.lock().unwrap();
                    let entry = map.entry(id.to_string()).or_default();
                    if !voices.is_empty() {
                        entry.voices = voices;
                    }
                    entry.updated_at = now_ms();
                }
                {
                    let mut active = self.active.lock().unwrap();
                    if !active.iter().any(|a| a == id) {
                        active.push(id.to_string());
                    }
                }
                self.workers.lock().await.insert(id.to_string(), worker);
                self.set_state(id, "running", Some("已激活".into()));
                Ok(self.state_of(id))
            }
            Err(err) => {
                worker.shutdown().await;
                let msg = format!("模型加载失败: {err}");
                self.set_state(id, "error", Some(msg.clone()));
                Err(anyhow!(msg))
            }
        }
    }

    pub async fn deactivate(&self, id: &str) -> Result<()> {
        let worker = self.workers.lock().await.remove(id);
        if let Some(worker) = worker {
            worker.shutdown().await;
        }
        self.active.lock().unwrap().retain(|a| a != id);
        self.set_state(id, "idle", Some("已禁用".into()));
        Ok(())
    }

    pub async fn deactivate_all(&self) {
        let workers: Vec<(String, Arc<Worker>)> = {
            let mut map = self.workers.lock().await;
            map.drain().collect()
        };
        for (id, worker) in workers {
            worker.shutdown().await;
            self.set_state(&id, "idle", Some("已禁用".into()));
        }
        self.active.lock().unwrap().clear();
    }

    pub async fn synthesize(&self, req: SynthRequest) -> Result<SynthResponse> {
        if req.text.trim().is_empty() {
            bail!("文本不能为空");
        }
        let spec = self.spec(&req.model)?.clone();

        let need_activate = {
            let workers = self.workers.lock().await;
            !workers
                .get(&spec.id)
                .map(|w| w.is_alive() && w.snapshot().ready)
                .unwrap_or(false)
        };
        if need_activate {
            self.activate(&spec.id).await?;
        }

        let worker = {
            let workers = self.workers.lock().await;
            workers
                .get(&spec.id)
                .cloned()
                .ok_or_else(|| anyhow!("模型未激活: {}", spec.id))?
        };

        let voice = req
            .voice
            .clone()
            .or_else(|| spec.voices.first().map(|v| v.id.clone()));

        let opts = SynthOptions {
            text: req.text.clone(),
            voice: voice.clone(),
            speed: if req.speed > 0.0 { req.speed } else { 1.0 },
            format: Some("wav".into()),
            extra: req.extra.clone(),
        };

        self.set_state(&spec.id, "running", Some("合成中".into()));
        let result: SynthResult = worker.synthesize(&opts).await?;

        let path = std::path::PathBuf::from(&result.audio_path);
        if !path.exists() {
            bail!("worker 未生成音频文件: {}", result.audio_path);
        }
        let file_name = path
            .file_name()
            .map(|f| f.to_string_lossy().to_string())
            .unwrap_or_default();

        self.set_state(&spec.id, "running", Some("已激活".into()));

        let response_meta = crate::history::HistoryMeta {
            model: Some(spec.id.clone()),
            voice: voice.clone(),
            text: Some(req.text.clone()),
            sample_rate: Some(result.sample_rate),
            duration_ms: Some(result.duration_ms),
        };
        // 写不进 sidecar 不算合成失败：音频本身是好的
        if let Err(err) = crate::history::record(&path, &response_meta) {
            self.events
                .warn("history", format!("生成记录写入失败：{err}"));
        }

        Ok(SynthResponse {
            model: spec.id.clone(),
            voice,
            audio_url: format!("/audio/{file_name}"),
            audio_path: result.audio_path,
            sample_rate: result.sample_rate,
            duration_ms: result.duration_ms,
            meta: result.meta,
        })
    }

    // ---------------------------------------------------------- 目录设置

    /// 当前的目录布局（「设置」页）。
    pub fn layout(&self) -> crate::paths::Layout {
        self.paths.layout()
    }

    /// 改目录。空字符串表示恢复默认值。
    pub fn update_layout(
        &self,
        models_dir: Option<String>,
        out_dir: Option<String>,
    ) -> Result<crate::paths::Layout> {
        let current = self.layout();
        let pick = |given: Option<String>, now: Option<std::path::PathBuf>| match given {
            None => now,
            Some(text) => {
                let text = text.trim();
                if text.is_empty() {
                    None
                } else {
                    Some(std::path::PathBuf::from(text))
                }
            }
        };
        let layout = crate::paths::Layout {
            models_dir: pick(models_dir, current.models_dir),
            out_dir: pick(out_dir, current.out_dir),
        };
        let saved = self.paths.set_layout(layout)?;
        self.events.info(
            "settings",
            format!(
                "目录已更新：权重 {}，产物 {}",
                self.paths.models_dir().display(),
                self.paths.out_dir().display()
            ),
        );
        Ok(saved)
    }

    // ---------------------------------------------------------- 生成记录

    /// 最近的生成记录（新的在前）。
    pub fn history(&self, limit: usize) -> Vec<crate::history::HistoryEntry> {
        crate::history::list(&self.paths, limit)
    }

    /// 删掉一条生成记录。
    pub fn delete_history(&self, file: &str) -> Result<()> {
        crate::history::remove(&self.paths, file)?;
        self.events.info("history", format!("已删除 {file}"));
        Ok(())
    }

    /// 运行期信息（给 UI 的“关于”面板）。
    pub fn info(&self) -> serde_json::Value {
        serde_json::json!({
            "version": env!("CARGO_PKG_VERSION"),
            "catalogSources": self.catalog.sources(),
            "hfEndpoint": self.hub.endpoint(),
            "paths": self.paths.describe().into_iter().collect::<HashMap<_, _>>(),
            "active": self.active_models(),
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::PathBuf;

    async fn scratch_core() -> (Arc<Core>, PathBuf) {
        // 测试里不探测 Hub：离线时 DNS 兜底会让整个进程退出时干等十几秒
        std::env::set_var("TTS_NO_PREWARM", "1");
        let root = std::env::temp_dir().join(format!("tts-core-{}", uuid::Uuid::new_v4()));
        let core = Core::init_with(Some(root.clone()))
            .await
            .expect("初始化 Core");
        (core, root)
    }

    fn breeze(core: &Core) -> ModelSpec {
        core.spec("breeze-tts-2").expect("breeze 存在").clone()
    }

    /// 在 HF 缓存里写一个「下了一半」的 blobs 文件。
    fn write_partial_cache(core: &Core, spec: &ModelSpec, bytes: usize) {
        let dir = core
            .paths
            .hf_home()
            .join(spec.repo_cache_dir().unwrap())
            .join("blobs");
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("deadbeef.incomplete"), vec![0u8; bytes]).unwrap();
    }

    #[tokio::test]
    async fn weights_start_missing_then_partial() {
        let (core, root) = scratch_core().await;
        let spec = breeze(&core);

        let st = core.weights_status(&spec, None, 0);
        assert_eq!(st.state, "missing");
        assert_eq!(st.downloaded_bytes, 0);
        assert_eq!(st.percent, None);

        write_partial_cache(&core, &spec, 1024);
        let st = core.weights_status(&spec, None, 4096);
        assert_eq!(st.state, "partial", "半截文件只能算 partial");
        assert_eq!(st.downloaded_bytes, 1024);
        assert_eq!(st.percent, Some(25.0));
        assert!(!st.ready());
        assert!(st.describe().contains("25%"));

        std::fs::remove_dir_all(&root).ok();
    }

    #[tokio::test]
    async fn marker_makes_weights_ready() {
        let (core, root) = scratch_core().await;
        let spec = breeze(&core);
        write_partial_cache(&core, &spec, 2048);

        core.write_marker(&spec, 2048, 1);
        let st = core.weights_status(&spec, None, 4096);
        assert_eq!(st.state, "ready");
        assert!(core.weights_cached(&spec));
        assert_eq!(st.downloaded_bytes, 2048);
        assert_eq!(st.percent, Some(100.0));

        // 缓存被删掉后标记应该失效（不能拿旧标记骗过激活）
        std::fs::remove_dir_all(core.paths.hf_home()).ok();
        assert!(!core.weights_cached(&spec));

        std::fs::remove_dir_all(&root).ok();
    }

    #[tokio::test]
    async fn activation_requires_finished_download() {
        let (core, root) = scratch_core().await;
        let spec = breeze(&core);
        write_partial_cache(&core, &spec, 512);

        let err = core
            .activate("breeze-tts-2")
            .await
            .expect_err("未下载完不应激活");
        let not_ready = err
            .downcast_ref::<NotReady>()
            .expect("应该是 NotReady（HTTP 409）");
        assert_eq!(not_ready.model, "breeze-tts-2");
        assert!(
            not_ready.message.contains("还不能激活"),
            "{}",
            not_ready.message
        );
        assert!(
            not_ready.message.contains("下载"),
            "提示里要指出下一步是「下载」：{}",
            not_ready.message
        );

        // 没有 worker 被启动
        assert!(core.active_model().is_none());

        std::fs::remove_dir_all(&root).ok();
    }

    #[tokio::test]
    async fn progress_events_feed_weights_status() {
        let (core, root) = scratch_core().await;
        core.events.progress_bytes(
            "breeze-tts-2",
            "download",
            Some(50.0),
            "正在下载 model.safetensors",
            Some(ProgressBytes {
                done: 50,
                total: 100,
                files_done: 1,
                files_total: 2,
                ..Default::default()
            }),
        );

        // 事件是后台任务消费的，等它落到 runtime 上
        for _ in 0..100 {
            if core.state_of("breeze-tts-2").progress.is_some() {
                break;
            }
            tokio::time::sleep(std::time::Duration::from_millis(10)).await;
        }
        let runtime = core.state_of("breeze-tts-2");
        let live = runtime.downloading().expect("应该有下载进度");
        assert_eq!(live.percent, Some(50.0));
        assert_eq!(live.message.as_deref(), Some("正在下载 model.safetensors"));

        let spec = breeze(&core);
        let weights = core.weights_status(&spec, Some(live), 0);
        assert_eq!(weights.state, "downloading");
        // 磁盘上还没有文件，靠实时字节兜底
        assert_eq!(weights.downloaded_bytes, 50);
        assert_eq!(weights.total_bytes, 100);
        assert_eq!(weights.percent, Some(50.0));
        assert!(!weights.ready());

        // 结束态把进度清掉，免得 UI 一直显示「下载中」
        core.events.status("breeze-tts-2", "ready", None);
        for _ in 0..100 {
            if core.state_of("breeze-tts-2").progress.is_none() {
                break;
            }
            tokio::time::sleep(std::time::Duration::from_millis(10)).await;
        }
        assert!(core.state_of("breeze-tts-2").progress.is_none());

        std::fs::remove_dir_all(&root).ok();
    }

    #[tokio::test]
    async fn local_dir_counts_as_ready() {
        let (core, root) = scratch_core().await;
        let mut spec = breeze(&core);
        spec.options = Some(serde_json::json!({ "local_dir": "/tmp/weights" }));

        let st = core.weights_status(&spec, None, 0);
        assert_eq!(st.state, "ready", "local_dir 不用下载，直接算就绪");
        assert!(st.describe().contains("已就绪"));
        assert!(core.weights_cached(&spec));

        std::fs::remove_dir_all(&root).ok();
    }

    #[test]
    fn human_bytes_is_sane() {
        assert_eq!(human_bytes(0), "0 B");
        assert_eq!(human_bytes(999), "999 B");
        assert_eq!(human_bytes(1536), "1.5 KiB");
        assert_eq!(human_bytes(3 * 1024 * 1024 * 1024), "3.0 GiB");
    }
}
