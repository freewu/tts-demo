//! 把 `python/` 下的 worker 源码编译进二进制，运行时解包到
//! `$TTS_HOME/runtime/python`。这样发布物只有一个可执行文件，
//! 首次启动即可用（无需用户手动准备 python 代码）。

use std::path::Path;

use anyhow::{Context, Result};
use rust_embed::RustEmbed;

use crate::paths::Paths;

#[derive(RustEmbed)]
#[folder = "../../python"]
#[exclude = "**/__pycache__/*"]
#[exclude = "**/*.pyc"]
#[exclude = ".venv/*"]
#[exclude = "*.egg-info/*"]
struct PythonAssets;

/// 解包内置 python 源码（内容不同才写入，可重复调用）。
pub fn ensure_python_assets(paths: &Paths) -> Result<usize> {
    let target = paths.python_dir();
    let mut written = 0usize;

    for file in PythonAssets::iter() {
        let rel = file.as_ref();
        if rel.ends_with('/') {
            continue;
        }
        let Some(content) = PythonAssets::get(rel) else {
            continue;
        };
        let dest = target.join(rel);
        if let Some(parent) = dest.parent() {
            std::fs::create_dir_all(parent)
                .with_context(|| format!("创建目录失败: {}", parent.display()))?;
        }
        let needs_write = match std::fs::read(&dest) {
            Ok(existing) => existing != content.data.as_ref(),
            Err(_) => true,
        };
        if needs_write {
            std::fs::write(&dest, content.data.as_ref())
                .with_context(|| format!("写入失败: {}", dest.display()))?;
            written += 1;
        }
    }

    if written > 0 {
        tracing::info!(target: "assets", "解包内置 python 源码 {} 个文件 -> {}", written, target.display());
    }
    Ok(written)
}

/// python 源码目录：优先仓库内开发目录，其次运行时解包目录。
pub fn resolve_python_dir(paths: &Paths) -> std::path::PathBuf {
    let dev = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../python");
    if dev.join("tts_worker").join("__main__.py").exists() {
        return dev.canonicalize().unwrap_or(dev);
    }
    paths.python_dir()
}

/// 前端构建产物目录（`web/dist`），开发态直接用仓库里的。
pub fn resolve_web_dir(paths: &Paths) -> Option<std::path::PathBuf> {
    let candidates = [
        Path::new(env!("CARGO_MANIFEST_DIR")).join("../../web/dist"),
        std::env::current_dir().unwrap_or_default().join("web/dist"),
        paths.runtime_dir().join("web"),
    ];
    candidates
        .into_iter()
        .find(|p| p.join("index.html").exists())
}
