use std::path::{Path, PathBuf};
use std::sync::{Arc, RwLock};

use anyhow::{bail, Context, Result};
use serde::{Deserialize, Serialize};

/// 用户可以改的目录布局（「设置」页）。
///
/// 两项目录都是可选的：`None` 表示用默认值。改 `models_dir` 等于换一个权重仓库，
/// 旧目录里的权重和 `ready.json` 不会跟过来 —— 换回来才又看得到。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct Layout {
    /// 权重缓存目录（同时作为 `HF_HOME`）。
    pub models_dir: Option<PathBuf>,
    /// 合成产物目录。
    pub out_dir: Option<PathBuf>,
}

impl Layout {
    /// 把空字符串/空路径当成「没设置」。
    pub fn normalized(mut self) -> Self {
        self.models_dir = self
            .models_dir
            .filter(|p| !p.as_os_str().is_empty() && p.to_string_lossy().trim() != "");
        self.out_dir = self
            .out_dir
            .filter(|p| !p.as_os_str().is_empty() && p.to_string_lossy().trim() != "");
        self
    }
}

/// 运行时目录布局。
///
/// 根目录优先级：`TTS_HOME` > 系统数据目录（Linux `~/.local/share`，Windows `%APPDATA%`）
/// > 当前目录下的 `.runtime`。
///
/// ```text
/// <root>/
///   config/models.toml     用户模型清单覆盖
///   config/layout.json     权重目录 / 产物目录的覆盖（「设置」页写的）
///   runtime/python/        内置的 python worker 源码（启动时解包）
///   venv/                  python 虚拟环境
///   models/                权重缓存（HF_HOME 指向这里）—— 可在设置里改
///   cache/out/             合成产物 wav/mp3 —— 可在设置里改
///   logs/
/// ```
#[derive(Debug, Clone)]
pub struct Paths {
    pub root: PathBuf,
    layout: Arc<RwLock<Layout>>,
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
        let paths = Self::with_root(root)?;
        Ok(paths)
    }

    pub fn with_root(root: impl Into<PathBuf>) -> Result<Self> {
        let root = root.into();
        let layout = Self::load_layout(&root);
        let paths = Self {
            root,
            layout: Arc::new(RwLock::new(layout)),
        };
        paths.ensure()?;
        Ok(paths)
    }

    fn load_layout(root: &Path) -> Layout {
        let file = root.join("config").join("layout.json");
        let Ok(raw) = std::fs::read_to_string(&file) else {
            return Layout::default();
        };
        serde_json::from_str::<Layout>(&raw)
            .map(Layout::normalized)
            .unwrap_or_default()
    }

    pub fn layout(&self) -> Layout {
        self.layout.read().map(|l| l.clone()).unwrap_or_default()
    }

    /// 写入新的目录布局并落盘。目录不存在会被创建，创建不了就整笔失败。
    pub fn set_layout(&self, layout: Layout) -> Result<Layout> {
        let layout = layout.normalized();
        for (label, dir) in [
            ("权重目录", layout.models_dir.as_ref()),
            ("产物目录", layout.out_dir.as_ref()),
        ] {
            let Some(dir) = dir else { continue };
            if !dir.is_absolute() {
                bail!("{label}必须写绝对路径：{}", dir.display());
            }
        }

        let file = self.root.join("config").join("layout.json");
        if let Some(parent) = file.parent() {
            std::fs::create_dir_all(parent)
                .with_context(|| format!("创建目录失败: {}", parent.display()))?;
        }
        let raw = serde_json::to_string_pretty(&layout)?;
        std::fs::write(&file, raw).with_context(|| format!("写入失败: {}", file.display()))?;

        {
            let mut current = self
                .layout
                .write()
                .map_err(|_| anyhow::anyhow!("目录设置锁被占用"))?;
            *current = layout.clone();
        }
        // 换了目录之后要立刻能用：建目录顺便验证路径可写
        self.ensure()?;
        Ok(layout)
    }

    pub fn layout_file(&self) -> PathBuf {
        self.root.join("config").join("layout.json")
    }

    pub fn default_models_dir(&self) -> PathBuf {
        self.root.join("models")
    }

    pub fn default_out_dir(&self) -> PathBuf {
        self.root.join("cache").join("out")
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

    /// 权重缓存，同时作为 `HF_HOME`（设置页可改）。
    pub fn models_dir(&self) -> PathBuf {
        self.layout()
            .models_dir
            .unwrap_or_else(|| self.default_models_dir())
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

    /// 合成产物目录（设置页可改）。
    pub fn out_dir(&self) -> PathBuf {
        self.layout()
            .out_dir
            .unwrap_or_else(|| self.default_out_dir())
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
        // 目录可能刚被改过：两边都规整一下再比，前缀比较才靠谱
        let dir = self.out_dir();
        let Ok(dir) = dir.canonicalize() else {
            return p.starts_with(&dir);
        };
        match p.canonicalize() {
            Ok(p) => p.starts_with(&dir),
            Err(_) => p.starts_with(&dir),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn scratch() -> Paths {
        let root = std::env::temp_dir().join(format!("tts-paths-{}", uuid::Uuid::new_v4()));
        Paths::with_root(root).expect("建临时目录失败")
    }

    #[test]
    fn default_dirs_live_under_the_root() {
        let paths = scratch();
        assert_eq!(paths.models_dir(), paths.root.join("models"));
        assert_eq!(paths.out_dir(), paths.root.join("cache").join("out"));
        assert_eq!(paths.layout(), Layout::default());
    }

    #[test]
    fn layout_survives_a_restart() {
        let paths = scratch();
        let models = paths.root.join("elsewhere").join("weights");
        let out = paths.root.join("elsewhere").join("audio");
        paths
            .set_layout(Layout {
                models_dir: Some(models.clone()),
                out_dir: Some(out.clone()),
            })
            .expect("写布局失败");

        assert!(models.is_dir(), "换目录后要顺手建出来");
        assert!(out.is_dir());
        assert_eq!(paths.models_dir(), models);

        // 重新打开（模拟重启）还能读回来
        let again = Paths::with_root(paths.root.clone()).expect("重新打开失败");
        assert_eq!(again.models_dir(), models);
        assert_eq!(again.out_dir(), out);
        assert_eq!(again.hf_home(), models.join("hub"));
    }

    #[test]
    fn clearing_the_layout_falls_back_to_defaults() {
        let paths = scratch();
        let models = paths.root.join("w");
        paths
            .set_layout(Layout {
                models_dir: Some(models),
                out_dir: Some(paths.root.join("a")),
            })
            .expect("写布局失败");
        paths.set_layout(Layout::default()).expect("清空布局失败");
        assert_eq!(paths.models_dir(), paths.default_models_dir());
        assert_eq!(paths.out_dir(), paths.default_out_dir());
    }

    #[test]
    fn relative_dirs_are_rejected() {
        let paths = scratch();
        let err = paths
            .set_layout(Layout {
                out_dir: Some(PathBuf::from("relative/out")),
                ..Layout::default()
            })
            .expect_err("相对路径不该被接受");
        assert!(err.to_string().contains("绝对路径"), "错误要说清楚: {err}");
        assert_eq!(paths.out_dir(), paths.default_out_dir(), "失败不能动现状");
    }

    #[test]
    fn empty_strings_mean_default() {
        let layout = Layout {
            models_dir: Some(PathBuf::new()),
            out_dir: Some(PathBuf::from("   ")),
        }
        .normalized();
        assert_eq!(layout, Layout::default());
    }
}
