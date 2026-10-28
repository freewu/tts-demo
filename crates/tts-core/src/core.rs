//! 门面：模型列表 / 环境准备 / 模型切换 / 合成。

use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use anyhow::{anyhow, bail, Result};
use serde::{Deserialize, Serialize};
use tokio::sync::Mutex as AsyncMutex;

use crate::assets;
use crate::env::PythonEnv;
use crate::events::EventBus;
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

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ModelRuntime {
    /// idle | preparing | ready | running | error
    pub state: String,
    pub message: Option<String>,
    pub updated_at: u64,
    pub voices: Vec<String>,
}

impl Default for ModelRuntime {
    fn default() -> Self {
        Self {
            state: "idle".into(),
            message: None,
            updated_at: now_ms(),
            voices: Vec::new(),
        }
    }
}

#[derive(Debug, Clone, Serialize)]
pub struct ModelInfo {
    #[serde(flatten)]
    pub spec: ModelSpec,
    pub runtime: ModelRuntime,
    pub active: bool,
    pub installed: bool,
    pub weights_cached: bool,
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
    active: Mutex<Option<String>>,
    /// 串行化 python 依赖安装，避免并发 pip 打架。
    install_lock: AsyncMutex<()>,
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
            active: Mutex::new(None),
            install_lock: AsyncMutex::new(()),
        });

        // 后台预热 Hub 元数据，避免首次 /api/models 被网络阻塞
        {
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
                                    "{} 可达：{} 个文件，{}",
                                    repo,
                                    info.files.len(),
                                    info.structure_hint()
                                ),
                            );
                        } else {
                            core.events.warn(
                                "hub",
                                format!(
                                    "{} 探测失败：{}",
                                    repo,
                                    info.error.unwrap_or_else(|| "未知原因".into())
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

    pub fn active_model(&self) -> Option<String> {
        self.active.lock().unwrap().clone()
    }

    pub fn is_active(&self, id: &str) -> bool {
        self.active
            .lock()
            .unwrap()
            .as_deref()
            .map(|a| a == id)
            .unwrap_or(false)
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

    pub fn weights_cached(&self, spec: &ModelSpec) -> bool {
        if spec.repo.trim().is_empty() {
            return true;
        }
        match spec.repo_cache_dir() {
            Some(dir) => self.paths.hf_home().join(dir).exists(),
            None => false,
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
            Err(err) => RepoInfo::failure(repo, self.hub.endpoint(), err.to_string()),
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
            let weights_cached = self.weights_cached(spec);
            out.push(ModelInfo {
                installed: self.extras_ready(&status, spec) && weights_cached,
                weights_cached,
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
        let _guard = self.install_lock.lock().await;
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

        if spec.probe {
            if let Some(info) = self.hub_info(&spec.repo, true).await {
                if info.exists {
                    self.events.info(
                        id,
                        format!(
                            "Hub 仓库可达：{}（{}，{} 个文件，{}）",
                            spec.repo,
                            info.pipeline_tag
                                .clone()
                                .unwrap_or_else(|| "未知任务".into()),
                            info.files.len(),
                            info.structure_hint()
                        ),
                    );
                } else {
                    self.events.warn(
                        id,
                        format!(
                            "Hub 探测失败：{}（可通过 HF_ENDPOINT 指向镜像）",
                            info.error.unwrap_or_else(|| "未知原因".into())
                        ),
                    );
                }
            }
        }

        // 用 worker 的 prefetch 命令下载权重，成功后立即退出释放内存
        self.set_state(id, "preparing", Some("下载权重".into()));
        let worker = Worker::spawn(&spec, &self.env, &self.paths, self.events.clone()).await?;
        let result = worker.prefetch().await;
        worker.shutdown().await;

        match result {
            Ok(_) => {
                self.set_state(id, "ready", Some("准备完成".into()));
                Ok(())
            }
            Err(err) => {
                let msg = format!("权重准备失败: {err}");
                self.set_state(id, "error", Some(msg.clone()));
                Err(anyhow!(msg))
            }
        }
    }

    /// 切换到指定模型：停掉其它 worker，加载当前模型。
    pub async fn activate(&self, id: &str) -> Result<ModelRuntime> {
        if self.is_active(id) {
            if let Some(worker) = self.workers.lock().await.get(id) {
                if worker.is_alive() && worker.snapshot().ready {
                    return Ok(self.state_of(id));
                }
            }
        }

        let spec = self.spec(id)?.clone();
        self.deactivate_all().await;

        self.set_state(id, "preparing", Some("加载模型".into()));
        let worker = match Worker::spawn(&spec, &self.env, &self.paths, self.events.clone()).await {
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
                *self.active.lock().unwrap() = Some(id.to_string());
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
        {
            let mut active = self.active.lock().unwrap();
            if active.as_deref() == Some(id) {
                *active = None;
            }
        }
        self.set_state(id, "idle", Some("已释放".into()));
        Ok(())
    }

    pub async fn deactivate_all(&self) {
        let workers: Vec<(String, Arc<Worker>)> = {
            let mut map = self.workers.lock().await;
            map.drain().collect()
        };
        for (id, worker) in workers {
            worker.shutdown().await;
            self.set_state(&id, "idle", Some("已切换到其它模型".into()));
        }
        *self.active.lock().unwrap() = None;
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

    /// 运行期信息（给 UI 的“关于”面板）。
    pub fn info(&self) -> serde_json::Value {
        serde_json::json!({
            "version": env!("CARGO_PKG_VERSION"),
            "catalogSources": self.catalog.sources(),
            "hfEndpoint": self.hub.endpoint(),
            "paths": self.paths.describe().into_iter().collect::<HashMap<_, _>>(),
            "active": self.active_model(),
        })
    }
}
