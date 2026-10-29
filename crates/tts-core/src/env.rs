//! 内置 Python 环境管理。
//!
//! 优先使用 `uv`（快 10~50 倍），没有 uv 时退回标准库 `venv` + `pip`。
//! 虚拟环境位于 `$TTS_HOME/venv`，项目源码由 [`crate::assets`] 解包到
//! `$TTS_HOME/runtime/python` 并以 editable 模式安装。

use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::Mutex;

use anyhow::{anyhow, bail, Context, Result};
use serde::{Deserialize, Serialize};
use tokio::io::{AsyncBufReadExt, BufReader};
use tokio::process::Command;

use crate::events::EventBus;
use crate::models::ModelSpec;
use crate::paths::Paths;

/// 需要在 venv 里探测的关键包 -> 对应模型 extras。
const MODULE_PROBES: &[(&str, &str)] = &[
    ("torch", "hf"),
    ("transformers", "hf"),
    ("huggingface_hub", "hf"),
    ("soundfile", "hf"),
    ("numpy", "hf"),
    ("edge_tts", "edge"),
    ("onnxruntime", "onnx"),
    ("TTS", "coqui"),
];

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct EnvStatus {
    /// venv 建好且 `tts_worker` 可导入。
    pub ready: bool,
    /// `uv` 或 `venv`
    pub tool: String,
    pub system_python: Option<String>,
    pub python_version: Option<String>,
    pub venv_python: Option<String>,
    pub extras: Vec<String>,
    pub modules: Vec<String>,
    /// 当前选择（或自动探测）到的基础解释器。
    pub base_python: Option<String>,
    /// 创建 venv 时用的基础解释器（记录在 venv 里）。
    pub venv_base: Option<String>,
    /// 选择变了但 venv 还是旧解释器。
    pub base_mismatch: bool,
    pub message: String,
}

#[derive(Debug)]
pub struct PythonEnv {
    python_dir: PathBuf,
    venv_dir: PathBuf,
    /// 选中的基础解释器；`None` 表示自动探测系统 python。
    base: Mutex<Option<PathBuf>>,
}

impl PythonEnv {
    pub fn new(python_dir: PathBuf, venv_dir: PathBuf) -> Self {
        Self {
            python_dir,
            venv_dir,
            base: Mutex::new(None),
        }
    }

    /// 设置基础解释器（由 [`crate::python::PythonManager`] 读取的选择驱动）。
    pub fn set_base(&self, base: Option<PathBuf>) {
        if let Ok(mut guard) = self.base.lock() {
            *guard = base;
        }
    }

    pub fn base(&self) -> Option<PathBuf> {
        self.base.lock().ok().and_then(|guard| guard.clone())
    }

    /// 记录/读取"这个 venv 是用谁建的"，用于提示需要重建。
    fn venv_base_file(&self) -> PathBuf {
        self.venv_dir.join(".tts-base.txt")
    }

    pub fn venv_base(&self) -> Option<String> {
        let raw = std::fs::read_to_string(self.venv_base_file()).ok()?;
        let text = raw.trim().to_string();
        (!text.is_empty()).then_some(text)
    }

    fn record_venv_base(&self) {
        let text = match self.base() {
            Some(path) => path.display().to_string(),
            None => "auto".to_string(),
        };
        std::fs::write(self.venv_base_file(), text).ok();
    }

    /// venv 已存在但基础解释器与当前选择不一致。
    pub fn base_mismatch(&self) -> bool {
        if !self.venv_python().exists() {
            return false;
        }
        let recorded = self.venv_base().unwrap_or_else(|| "auto".to_string());
        let current = match self.base() {
            Some(path) => path.display().to_string(),
            None => "auto".to_string(),
        };
        recorded != current
    }

    /// 删除 venv（下次 `install` 会用当前基础解释器重建）。
    pub async fn recreate_venv(&self, bus: &EventBus) -> Result<()> {
        if self.venv_dir.exists() {
            bus.info("env", format!("删除旧虚拟环境 {}", self.venv_dir.display()));
            std::fs::remove_dir_all(&self.venv_dir)
                .with_context(|| format!("删除 {} 失败", self.venv_dir.display()))?;
        }
        Ok(())
    }

    pub fn python_dir(&self) -> &Path {
        &self.python_dir
    }

    pub fn venv_dir(&self) -> &Path {
        &self.venv_dir
    }

    pub fn venv_python(&self) -> PathBuf {
        if cfg!(windows) {
            let exe = self.venv_dir.join("Scripts").join("python.exe");
            if exe.exists() {
                return exe;
            }
            let fallback = self.venv_dir.join("bin").join("python");
            if fallback.exists() {
                return fallback;
            }
            exe
        } else {
            self.venv_dir.join("bin").join("python")
        }
    }

    pub async fn venv_ready(&self) -> bool {
        self.venv_python().exists() && self.probe_modules().await.is_ok()
    }

    async fn probe_modules(&self) -> Result<Vec<String>> {
        let py = self.venv_python();
        if !py.exists() {
            bail!("venv python 不存在");
        }
        let names: Vec<String> = MODULE_PROBES
            .iter()
            .map(|(m, _)| format!("\"{m}\""))
            .collect();
        let script = format!(
            "import importlib.util as u, json\n\
             mods=[{}]\n\
             out=[m for m in mods if u.find_spec(m) is not None]\n\
             print(json.dumps(out))",
            names.join(",")
        );
        let out = tokio::time::timeout(
            std::time::Duration::from_secs(20),
            Command::new(&py).arg("-c").arg(script).output(),
        )
        .await
        .map_err(|_| anyhow!("探测 python 包超时"))?
        .with_context(|| format!("执行 {} 失败", py.display()))?;
        let stdout = String::from_utf8_lossy(&out.stdout);
        let mods: Vec<String> = serde_json::from_str(stdout.trim()).unwrap_or_default();
        Ok(mods)
    }

    pub async fn status(&self, tool_hint: Option<&str>) -> EnvStatus {
        let venv_python = self.venv_python();
        let venv_exists = venv_python.exists();
        let modules = if venv_exists {
            self.probe_modules().await.unwrap_or_default()
        } else {
            Vec::new()
        };
        let base_installed = {
            let py = venv_python.clone();
            let dir = self.python_dir.clone();
            tokio::time::timeout(
                std::time::Duration::from_secs(20),
                Command::new(&py)
                    .arg("-c")
                    .arg("import tts_worker, sys; print(tts_worker.__file__)")
                    .env("PYTHONPATH", &dir)
                    .output(),
            )
            .await
            .ok()
            .and_then(|r| r.ok())
            .map(|o| o.status.success())
            .unwrap_or(false)
        };
        let ready = venv_exists && base_installed;

        EnvStatus {
            ready,
            tool: tool_hint.unwrap_or("venv").to_string(),
            system_python: self.detect_system_python().await,
            python_version: None,
            venv_python: venv_exists.then(|| venv_python.display().to_string()),
            extras: MODULE_PROBES
                .iter()
                .filter(|(m, _)| modules.iter().any(|x| x == m))
                .map(|(_, e)| e.to_string())
                .collect::<Vec<_>>()
                .into_iter()
                .fold(Vec::new(), |mut acc, e| {
                    if !acc.contains(&e) {
                        acc.push(e);
                    }
                    acc
                }),
            modules,
            base_python: match self.base() {
                Some(path) => Some(path.display().to_string()),
                None => self.detect_system_python().await,
            },
            venv_base: self.venv_base(),
            base_mismatch: self.base_mismatch(),
            message: if ready {
                "python 环境已就绪".into()
            } else if venv_exists {
                "venv 已创建，但 tts_worker 尚未安装".into()
            } else {
                "尚未创建 python 环境".into()
            },
        }
    }

    /// 找一个可用的系统 python（供测试/兜底使用）。
    pub async fn detect_system_python(&self) -> Option<String> {
        for candidate in ["python3", "python", "py"] {
            let ok = tokio::time::timeout(
                std::time::Duration::from_secs(10),
                Command::new(candidate)
                    .arg("-c")
                    .arg("import sys;print(sys.version.split()[0])")
                    .output(),
            )
            .await
            .ok()
            .and_then(|r| r.ok())
            .map(|o| o.status.success())
            .unwrap_or(false);
            if ok {
                return Some(candidate.to_string());
            }
        }
        None
    }

    pub async fn detect_uv() -> Option<String> {
        let out = tokio::time::timeout(
            std::time::Duration::from_secs(10),
            Command::new("uv").arg("--version").output(),
        )
        .await
        .ok()
        .and_then(|r| r.ok())?;
        out.status
            .success()
            .then(|| String::from_utf8_lossy(&out.stdout).trim().to_string())
    }

    /// 创建 venv（幂等）。
    pub async fn ensure_venv(&self, bus: &EventBus) -> Result<()> {
        if self.venv_python().exists() {
            return Ok(());
        }
        bus.env("installing", "正在创建 python 虚拟环境…");

        let base = self.base();
        if let Some(uv) = Self::detect_uv().await {
            bus.info("env", format!("使用 uv 创建 venv ({uv})"));
            let mut cmd = Command::new("uv");
            cmd.arg("venv").arg("--seed");
            if let Some(base) = &base {
                cmd.arg("--python").arg(base);
            }
            let out = run_streaming(
                cmd.arg(&self.venv_dir)
                    .stdout(Stdio::piped())
                    .stderr(Stdio::piped()),
                bus,
                "env",
            )
            .await;
            match out {
                Ok(true) => {}
                Ok(false) => {
                    bus.warn("env", "uv 创建 venv 失败，回退到 venv 模块");
                }
                Err(e) => {
                    bus.warn("env", format!("uv 创建 venv 出错: {e}，回退到 venv 模块"));
                }
            }
        }

        if !self.venv_python().exists() {
            let system = match &base {
                Some(path) => path.display().to_string(),
                None => self
                    .detect_system_python()
                    .await
                    .ok_or_else(|| anyhow!("找不到可用的系统 python（需要 python >= 3.9）"))?,
            };
            bus.info("env", format!("使用 {system} -m venv 创建虚拟环境"));
            let ok = run_streaming(
                Command::new(&system)
                    .arg("-m")
                    .arg("venv")
                    .arg(&self.venv_dir),
                bus,
                "env",
            )
            .await?;
            if !ok {
                bail!("创建虚拟环境失败");
            }
        }

        if !self.venv_python().exists() {
            bail!("虚拟环境创建失败，未找到 {}", self.venv_python().display());
        }
        self.record_venv_base();
        bus.env("installing", "虚拟环境就绪");
        Ok(())
    }

    /// 安装（或补装）worker 及其 extras。幂等：重复调用只会安装缺的部分。
    pub async fn install(&self, bus: &EventBus, extras: &[String]) -> Result<()> {
        self.ensure_venv(bus).await?;

        let spec = if extras.is_empty() {
            ".".to_string()
        } else {
            format!(".[{}]", extras.join(","))
        };
        let uv = Self::detect_uv().await;
        let mut cmd = if uv.is_some() {
            let mut c = Command::new("uv");
            c.arg("pip")
                .arg("install")
                .arg("--python")
                .arg(self.venv_python())
                .arg("-e")
                .arg(&spec);
            c
        } else {
            let mut c = Command::new(self.venv_python());
            c.arg("-m")
                .arg("pip")
                .arg("install")
                .arg("--upgrade")
                .arg("-e")
                .arg(&spec);
            c
        };
        cmd.current_dir(&self.python_dir);
        bus.env("installing", format!("安装 python 依赖（-e {spec}）…"));
        bus.info(
            "env",
            format!(
                "在 {} 中执行 pip install -e {}",
                self.python_dir.display(),
                spec
            ),
        );

        let ok = run_streaming(&mut cmd, bus, "pip").await?;
        if !ok {
            bus.env("error", "python 依赖安装失败");
            bail!("python 依赖安装失败，详见日志");
        }

        bus.env("ready", "python 环境就绪");
        Ok(())
    }

    /// 直接使用 venv python 构造一条命令。
    pub fn command(&self) -> Command {
        Command::new(self.venv_python())
    }

    /// 构造 worker 子进程命令（JSONL 协议，stdio 交互）。
    /// `hf_endpoint`：后端探测时实际通的那个端点（官方站不通会自动退到镜像）。
    /// 不传就只看进程环境里的 `HF_ENDPOINT`。
    pub fn worker_command(
        &self,
        spec: &ModelSpec,
        paths: &Paths,
        hf_endpoint: Option<&str>,
    ) -> Command {
        let mut cmd = Command::new(self.venv_python());
        cmd.arg("-m")
            .arg("tts_worker")
            .arg("serve")
            .arg("--model-id")
            .arg(&spec.id)
            .arg("--model-name")
            .arg(&spec.name)
            .arg("--engine")
            .arg(&spec.engine)
            .arg("--repo")
            .arg(&spec.repo)
            .arg("--sample-rate")
            .arg(spec.sample_rate.to_string())
            .arg("--voices")
            .arg(serde_json::to_string(&spec.voices).unwrap_or_else(|_| "[]".into()))
            .arg("--options")
            .arg(spec.options_json().to_string())
            .arg("--cache-dir")
            .arg(paths.hf_home())
            .arg("--out-dir")
            .arg(paths.out_dir());

        cmd.current_dir(&self.python_dir);
        cmd.env("PYTHONUNBUFFERED", "1")
            .env("PYTHONIOENCODING", "utf-8")
            .env("PYTHONPATH", &self.python_dir)
            .env("TTS_HOME", &paths.root)
            .env("HF_HOME", paths.models_dir())
            .env("HF_HUB_CACHE", paths.hf_home())
            .env("HF_HUB_DISABLE_TELEMETRY", "1");
        // 用户在环境里显式指定的优先，其次是后端探测出来的那个
        // （两者一致时也是显式的更好：worker 少一次自己的判断）。
        let endpoint = std::env::var("HF_ENDPOINT")
            .ok()
            .filter(|e| !e.trim().is_empty())
            .or_else(|| hf_endpoint.map(|e| e.to_string()));
        if let Some(endpoint) = endpoint {
            cmd.env("HF_ENDPOINT", endpoint);
        }
        cmd.kill_on_drop(true);
        cmd
    }
}

/// 运行命令并把输出逐行推到事件总线。返回是否成功（exit code 0）。
pub async fn run_streaming(cmd: &mut Command, bus: &EventBus, source: &str) -> Result<bool> {
    cmd.stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    let mut child = cmd
        .spawn()
        .with_context(|| format!("无法启动命令: {cmd:?}"))?;

    let stdout = child.stdout.take();
    let stderr = child.stderr.take();

    let bus_out = bus.clone();
    let src_out = source.to_string();
    let out_task = tokio::spawn(async move {
        if let Some(stdout) = stdout {
            let mut lines = BufReader::new(stdout).lines();
            while let Ok(Some(line)) = lines.next_line().await {
                bus_out.info(&src_out, line);
            }
        }
    });

    let bus_err = bus.clone();
    let src_err = source.to_string();
    let err_task = tokio::spawn(async move {
        if let Some(stderr) = stderr {
            let mut lines = BufReader::new(stderr).lines();
            while let Ok(Some(line)) = lines.next_line().await {
                bus_err.warn(&src_err, line);
            }
        }
    });

    let status = child.wait().await.context("等待子进程失败")?;
    let _ = out_task.await;
    let _ = err_task.await;
    Ok(status.success())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn scratch() -> PathBuf {
        std::env::temp_dir().join(format!("tts-env-{}", uuid::Uuid::new_v4()))
    }

    #[test]
    fn base_selection_drives_venv_marker() {
        let root = scratch();
        let venv = root.join("venv");
        let bin = if cfg!(windows) { "Scripts" } else { "bin" };
        let exe = if cfg!(windows) {
            "python.exe"
        } else {
            "python"
        };
        std::fs::create_dir_all(venv.join(bin)).unwrap();
        std::fs::write(venv.join(bin).join(exe), b"").unwrap();

        let env = PythonEnv::new(root.join("python"), venv.clone());
        // 没记录 + 未选择 -> 视为一致
        assert!(!env.base_mismatch());
        assert_eq!(env.venv_base(), None);

        // 选了新的基础解释器 -> 需要重建
        env.set_base(Some(PathBuf::from("/opt/python3/bin/python3")));
        assert!(env.base_mismatch());

        // 记录后一致
        std::fs::write(venv.join(".tts-base.txt"), "/opt/python3/bin/python3").unwrap();
        assert_eq!(env.venv_base().as_deref(), Some("/opt/python3/bin/python3"));
        assert!(!env.base_mismatch());

        std::fs::remove_dir_all(&root).ok();
    }
}
