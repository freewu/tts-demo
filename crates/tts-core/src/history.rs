//! 生成记录：合成完成后在产物旁边写一份 sidecar JSON，
//! 列表直接从产物目录扫出来 —— 这样换机器/换目录也不会丢历史。

use std::path::{Path, PathBuf};

use anyhow::{bail, Context, Result};
use serde::{Deserialize, Serialize};

use crate::paths::Paths;

/// 算作「生成音频」的扩展名。
const AUDIO_EXTS: [&str; 3] = ["wav", "mp3", "flac"];

/// 一条生成记录的元数据（sidecar 的内容，字段全可选：老文件可能没有）。
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct HistoryMeta {
    pub model: Option<String>,
    pub voice: Option<String>,
    pub text: Option<String>,
    pub sample_rate: Option<u32>,
    pub duration_ms: Option<u64>,
}

/// 给 UI 的一条生成记录。
#[derive(Debug, Clone, Serialize)]
pub struct HistoryEntry {
    /// 文件名（不含目录，UI 用它做播放/删除的 key）。
    pub file: String,
    pub path: String,
    pub audio_url: String,
    pub bytes: u64,
    /// 生成时间（毫秒时间戳，取文件修改时间）。
    pub created_at: u64,
    #[serde(flatten)]
    pub meta: HistoryMeta,
}

/// 产物对应的 sidecar：`xxx.wav` → `xxx.wav.json`。
pub fn sidecar(audio: &Path) -> PathBuf {
    let mut name = audio.as_os_str().to_os_string();
    name.push(".json");
    PathBuf::from(name)
}

fn is_audio(path: &Path) -> bool {
    path.extension()
        .and_then(|e| e.to_str())
        .map(|e| AUDIO_EXTS.contains(&e.to_ascii_lowercase().as_str()))
        .unwrap_or(false)
}

fn now_ms() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_millis() as u64)
        .unwrap_or_default()
}

/// 记一条生成历史（写 sidecar）。写失败不影响合成本身。
pub fn record(audio: &Path, meta: &HistoryMeta) -> Result<()> {
    let file = sidecar(audio);
    let raw = serde_json::to_string_pretty(&serde_json::json!({
        "model": meta.model,
        "voice": meta.voice,
        "text": meta.text,
        "sample_rate": meta.sample_rate,
        "duration_ms": meta.duration_ms,
        "at": now_ms(),
    }))?;
    std::fs::write(&file, raw).with_context(|| format!("写入 {} 失败", file.display()))?;
    Ok(())
}

/// 列出产物目录里的生成记录，新的在前。
pub fn list(paths: &Paths, limit: usize) -> Vec<HistoryEntry> {
    let dir = paths.out_dir();
    let Ok(entries) = std::fs::read_dir(&dir) else {
        return Vec::new();
    };

    let mut out: Vec<HistoryEntry> = Vec::new();
    for entry in entries.flatten() {
        let path = entry.path();
        if !path.is_file() || !is_audio(&path) {
            continue;
        }
        let Some(file) = path.file_name().map(|f| f.to_string_lossy().to_string()) else {
            continue;
        };
        let info = entry.metadata().ok();
        let created_at = info
            .as_ref()
            .and_then(|m| m.modified().ok())
            .and_then(|t| t.duration_since(std::time::UNIX_EPOCH).ok())
            .map(|d| d.as_millis() as u64)
            .unwrap_or_default();
        let meta = std::fs::read_to_string(sidecar(&path))
            .ok()
            .and_then(|raw| serde_json::from_str::<HistoryMeta>(&raw).ok())
            .unwrap_or_default();
        out.push(HistoryEntry {
            audio_url: format!("/audio/{file}"),
            file,
            path: path.display().to_string(),
            bytes: info.map(|m| m.len()).unwrap_or(0),
            created_at,
            meta,
        });
    }

    out.sort_by_key(|e| std::cmp::Reverse(e.created_at));
    out.truncate(if limit == 0 { usize::MAX } else { limit });
    out
}

/// 删掉一条生成记录（音频 + sidecar）。只能删产物目录里的东西。
pub fn remove(paths: &Paths, file: &str) -> Result<()> {
    if file.is_empty() || file.contains(['/', '\\']) || file.contains("..") {
        bail!("非法的文件名：{file}");
    }
    let path = paths.out_dir().join(file);
    if !is_audio(&path) {
        bail!("不是音频文件：{file}");
    }
    if !path.starts_with(paths.out_dir()) {
        bail!("文件不在产物目录里：{file}");
    }
    if path.exists() {
        std::fs::remove_file(&path).with_context(|| format!("删除失败: {}", path.display()))?;
    }
    let meta = sidecar(&path);
    if meta.exists() {
        let _ = std::fs::remove_file(&meta);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn scratch() -> Paths {
        let root = std::env::temp_dir().join(format!("tts-history-{}", uuid::Uuid::new_v4()));
        Paths::with_root(root).expect("建临时目录失败")
    }

    fn touch(paths: &Paths, name: &str, meta: Option<HistoryMeta>) -> PathBuf {
        let path = paths.out_dir().join(name);
        std::fs::write(&path, b"RIFF....").expect("写测试音频失败");
        if let Some(meta) = meta {
            record(&path, &meta).expect("写 sidecar 失败");
        }
        path
    }

    #[test]
    fn records_come_back_with_their_metadata() {
        let paths = scratch();
        touch(
            &paths,
            "mock-1-abc.wav",
            Some(HistoryMeta {
                model: Some("mock".into()),
                voice: Some("formant".into()),
                text: Some("你好".into()),
                sample_rate: Some(24_000),
                duration_ms: Some(1_500),
            }),
        );

        let items = list(&paths, 50);
        assert_eq!(items.len(), 1);
        let entry = &items[0];
        assert_eq!(entry.file, "mock-1-abc.wav");
        assert_eq!(entry.audio_url, "/audio/mock-1-abc.wav");
        assert_eq!(entry.meta.model.as_deref(), Some("mock"));
        assert_eq!(entry.meta.duration_ms, Some(1_500));
        assert!(entry.created_at > 0);
    }

    #[test]
    fn files_without_sidecar_still_show_up() {
        let paths = scratch();
        touch(&paths, "edge-tts-2-def.mp3", None);
        let items = list(&paths, 50);
        assert_eq!(items.len(), 1, "老文件（没有 sidecar）也要能播");
        assert!(items[0].meta.model.is_none());
    }

    #[test]
    fn only_audio_files_are_listed() {
        let paths = scratch();
        touch(&paths, "a.wav", None);
        std::fs::write(paths.out_dir().join("notes.txt"), b"x").unwrap();
        std::fs::write(paths.out_dir().join("a.wav.json"), b"{}").unwrap();
        assert_eq!(list(&paths, 50).len(), 1, "sidecar 和别的文件不算记录");
    }

    #[test]
    fn newest_first_and_limit_applies() {
        let paths = scratch();
        let old = touch(&paths, "old.wav", None);
        // mtime 精度不一定够，用显式的时间戳把旧的压下去
        let one_hour_ago = std::time::SystemTime::now() - std::time::Duration::from_secs(3600);
        std::fs::File::options()
            .write(true)
            .open(&old)
            .unwrap()
            .set_modified(one_hour_ago)
            .unwrap();
        touch(&paths, "new.wav", None);

        let items = list(&paths, 50);
        assert_eq!(items[0].file, "new.wav", "新的在前");
        assert_eq!(list(&paths, 1).len(), 1);
    }

    #[test]
    fn removing_a_record_takes_the_sidecar_too() {
        let paths = scratch();
        touch(
            &paths,
            "x.wav",
            Some(HistoryMeta {
                model: Some("x".into()),
                ..Default::default()
            }),
        );
        remove(&paths, "x.wav").expect("删除失败");
        assert!(!paths.out_dir().join("x.wav").exists());
        assert!(!sidecar(&paths.out_dir().join("x.wav")).exists());
        assert!(list(&paths, 50).is_empty());
    }

    #[test]
    fn refuses_to_delete_outside_the_out_dir() {
        let paths = scratch();
        for bad in ["../secret.wav", "sub/x.wav", "", "x.txt"] {
            assert!(remove(&paths, bad).is_err(), "{bad} 不该被删");
        }
    }
}
