//! 内置 Python 环境管理。
//!
//! 优先使用 `uv`（快 10~50 倍），没有 uv 时退回标准库 `venv` + `pip`。
//! 虚拟环境位于 `$TTS_HOME/venv`，项目源码由 [`crate::assets`] 解包到
//! `$TTS_HOME/runtime/python` 并以 editable 模式安装。

use std::path::{Path, PathBuf};
use std::process::Stdio;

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
    pub message: String,
}

#[derive(Debug, Clone)]
pub struct PythonEnv {
    python_dir: PathBuf,
    venv_dir: PathBuf,
}

impl PythonEnv {
    pub fn new(python_dir: PathBuf, venv_dir: PathBuf) -> Self {
        Self {
            python_dir,
            venv_dir,
        }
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
            message: if ready {
                "python 环境已就绪".into()
            } else if venv_exists {
                "venv 已创建，但 tts_worker 尚未安装".into()
            } else {
                "尚未创建 python 环境".into()
            },
        }
    }

    /// 找一个可用的系统 python。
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

        if let Some(uv) = Self::detect_uv().await {
            bus.info("env", format!("使用 uv 创建 venv ({uv})"));
            let out = run_streaming(
                Command::new("uv")
                    .arg("venv")
                    .arg("--seed")
                    .arg(&self.venv_dir)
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
            let system = self
                .detect_system_python()
                .await
                .ok_or_else(|| anyhow!("找不到可用的系统 python（需要 python >= 3.9）"))?;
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
    pub fn worker_command(&self, spec: &ModelSpec, paths: &Paths) -> Command {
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
        if let Ok(endpoint) = std::env::var("HF_ENDPOINT") {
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
