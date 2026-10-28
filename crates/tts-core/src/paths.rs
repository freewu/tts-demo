use std::path::{Path, PathBuf};

use anyhow::{Context, Result};

/// 运行时目录布局。
///
/// 根目录优先级：`TTS_HOME` > 系统数据目录（Linux `~/.local/share`，Windows `%APPDATA%`）
/// > 当前目录下的 `.runtime`。
///
/// ```text
/// <root>/
///   config/models.toml     用户模型清单覆盖
///   runtime/python/        内置的 python worker 源码（启动时解包）
///   venv/                  python 虚拟环境
///   models/                权重缓存（HF_HOME 指向这里）
///   cache/out/             合成产物 wav
///   logs/
/// ```
#[derive(Debug, Clone)]
pub struct Paths {
    pub root: PathBuf,
}

impl Paths {
    pub fn resolve() -> Result<Self> {
        let root = match std::env::var_os("TTS_HOME") {
            Some(v) if !v.is_empty() => PathBuf::from(v),
            _ => match dirs::data_dir() {
                Some(d) => d.join("tts-manager"),
                None => std::env::current_dir()
                    .context("无法确定当前目录")?
                    .join(".runtime"),
            },
        };
        let paths = Self {
            root: root.canonicalize().unwrap_or(root),
        };
        paths.ensure()?;
        Ok(paths)
    }

    pub fn with_root(root: impl Into<PathBuf>) -> Result<Self> {
        let paths = Self { root: root.into() };
        paths.ensure()?;
        Ok(paths)
    }

    pub fn ensure(&self) -> Result<()> {
        for dir in [
            self.root.clone(),
            self.runtime_dir(),
            self.python_dir(),
            self.pythons_dir(),
            self.venv_dir(),
            self.models_dir(),
            self.out_dir(),
            self.logs_dir(),
            self.root.join("config"),
        ] {
            std::fs::create_dir_all(&dir)
                .with_context(|| format!("创建目录失败: {}", dir.display()))?;
        }
        Ok(())
    }

    pub fn runtime_dir(&self) -> PathBuf {
        self.root.join("runtime")
    }

    /// 内置 python worker 源码解包位置。
    pub fn python_dir(&self) -> PathBuf {
        self.runtime_dir().join("python")
    }

    pub fn venv_dir(&self) -> PathBuf {
        self.root.join("venv")
    }

    /// 应用内下载/托管的 python 版本，每个版本一个子目录（如 `3.12.7/bin/python3`）。
    pub fn pythons_dir(&self) -> PathBuf {
        self.root.join("pythons")
    }

    /// python 解释器选择（`base = "..."`）。
    pub fn python_settings_file(&self) -> PathBuf {
        self.root.join("config").join("python.toml")
    }

    /// 权重缓存，同时作为 `HF_HOME`。
    pub fn models_dir(&self) -> PathBuf {
        self.root.join("models")
    }

    pub fn hf_home(&self) -> PathBuf {
        self.models_dir().join("hub")
    }

    /// 每个模型的元数据目录（下载完成标记等），与权重缓存分开。
    pub fn model_state_dir(&self, model_id: &str) -> PathBuf {
        self.models_dir().join("state").join(model_id)
    }

    /// 权重下载完成的标记文件：只有它的存在才能激活模型。
    pub fn model_ready_marker(&self, model_id: &str) -> PathBuf {
        self.model_state_dir(model_id).join("ready.json")
    }

    pub fn out_dir(&self) -> PathBuf {
        self.root.join("cache").join("out")
    }

    pub fn logs_dir(&self) -> PathBuf {
        self.root.join("logs")
    }

    pub fn config_file(&self) -> PathBuf {
        self.root.join("config").join("models.toml")
    }

    /// 仓库内随源码分发的模型清单（开发态）。
    pub fn dev_config_file(&self) -> Option<PathBuf> {
        let p = std::env::current_dir()
            .ok()?
            .join("config")
            .join("models.toml");
        p.exists().then_some(p)
    }

    pub fn describe(&self) -> Vec<(&'static str, String)> {
        vec![
            ("root", self.root.display().to_string()),
            ("python", self.python_dir().display().to_string()),
            ("venv", self.venv_dir().display().to_string()),
            ("pythons", self.pythons_dir().display().to_string()),
            ("models", self.hf_home().display().to_string()),
            ("output", self.out_dir().display().to_string()),
        ]
    }

    /// 生成一个输出音频路径。
    pub fn new_output_path(&self, model_id: &str) -> PathBuf {
        let stamp = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.as_millis())
            .unwrap_or_default();
        let name = format!(
            "{}-{}-{}.wav",
            model_id,
            stamp,
            uuid::Uuid::new_v4().simple()
        );
        self.out_dir().join(name)
    }

    pub fn is_inside_out_dir(&self, p: &Path) -> bool {
        p.starts_with(self.out_dir())
    }
}
