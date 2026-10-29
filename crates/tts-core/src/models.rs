use std::collections::BTreeMap;
use std::path::Path;

use anyhow::{Context, Result};
use serde::{Deserialize, Serialize};

use crate::paths::Paths;

/// 编译期内置的默认清单（仓库里的 `config/models.toml`）。
pub const DEFAULT_CATALOG: &str = include_str!("../../../config/models.toml");

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct Voice {
    pub id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub language: Option<String>,
    #[serde(default)]
    pub gender: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ModelSpec {
    pub id: String,
    pub name: String,
    /// worker 侧引擎实现：`mock` | `edge` | `hf-transformers` | `coqui`
    pub engine: String,
    #[serde(default)]
    pub repo: String,
    #[serde(default)]
    pub description: String,
    #[serde(default)]
    pub languages: Vec<String>,
    #[serde(default)]
    pub voices: Vec<Voice>,
    #[serde(default)]
    pub sample_rate: u32,
    /// python 可选依赖组，对应 `python/pyproject.toml` 的 `[project.optional-dependencies]`。
    #[serde(default)]
    pub extras: Vec<String>,
    #[serde(default)]
    pub requires_gpu: bool,
    #[serde(default)]
    pub size_hint: String,
    #[serde(default)]
    pub tags: Vec<String>,
    #[serde(default)]
    pub featured: bool,
    /// 是否在准备阶段联网探测 Hub 元数据。
    #[serde(default)]
    pub probe: bool,
    /// 透传给 worker 的引擎参数。
    #[serde(default)]
    pub options: Option<serde_json::Value>,
}

impl ModelSpec {
    pub fn extras(&self) -> &[String] {
        &self.extras
    }

    pub fn options_json(&self) -> serde_json::Value {
        self.options
            .clone()
            .unwrap_or_else(|| serde_json::json!({}))
    }

    /// HuggingFace 缓存目录名，例如 `models--BreezeBlue--Breeze-TTS-2`。
    pub fn repo_cache_dir(&self) -> Option<String> {
        let (owner, name) = self.repo.split_once('/')?;
        Some(format!("models--{}--{}", owner, name))
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
struct CatalogFile {
    #[serde(default)]
    models: Vec<ModelSpec>,
}

#[derive(Debug, Clone)]
pub struct Catalog {
    models: Vec<ModelSpec>,
    sources: Vec<String>,
}

impl Catalog {
    /// 加载体检顺序：内置默认 → 当前目录 `config/models.toml` → `$TTS_HOME/config/models.toml`
    /// （或 `TTS_MODELS_FILE`）。后加载的同 id 条目覆盖先前的。
    pub fn load(paths: &Paths) -> Result<Self> {
        let mut map: BTreeMap<String, ModelSpec> = BTreeMap::new();
        let mut sources = Vec::new();
        let mut order: Vec<String> = Vec::new();

        let mut ingest = |raw: &str, origin: &str| -> Result<()> {
            let parsed: CatalogFile =
                toml::from_str(raw).with_context(|| format!("解析模型清单失败: {origin}"))?;
            sources.push(origin.to_string());
            for spec in parsed.models {
                if spec.id.trim().is_empty() {
                    continue;
                }
                if !order.contains(&spec.id) {
                    order.push(spec.id.clone());
                }
                map.insert(spec.id.clone(), spec);
            }
            Ok(())
        };

        ingest(DEFAULT_CATALOG, "builtin")?;

        let extra_files = [
            paths.dev_config_file(),
            std::env::var_os("TTS_MODELS_FILE").map(|p| Path::new(&p).to_path_buf()),
            Some(paths.config_file()).filter(|p| p.exists()),
        ];
        for file in extra_files.into_iter().flatten() {
            if let Ok(raw) = std::fs::read_to_string(&file) {
                ingest(&raw, &file.display().to_string())?;
            }
        }

        let models = order
            .into_iter()
            .filter_map(|id| map.remove(&id))
            .collect::<Vec<_>>();

        if models.is_empty() {
            anyhow::bail!("模型清单为空");
        }

        Ok(Self { models, sources })
    }

    pub fn all(&self) -> &[ModelSpec] {
        &self.models
    }

    pub fn get(&self, id: &str) -> Option<&ModelSpec> {
        self.models.iter().find(|m| m.id == id)
    }

    pub fn sources(&self) -> &[String] {
        &self.sources
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn parse(raw: &str) -> CatalogFile {
        toml::from_str(raw).expect("清单应可解析")
    }

    #[test]
    fn builtin_catalog_is_valid() {
        let file = parse(DEFAULT_CATALOG);
        assert!(!file.models.is_empty(), "内置清单不应为空");
        let ids: Vec<_> = file.models.iter().map(|m| m.id.as_str()).collect();
        assert!(ids.contains(&"breeze-tts-2"), "应内置 BreezeTTS 2");
        assert!(ids.contains(&"mock"), "应内置 mock 引擎用于离线自测");
        for spec in &file.models {
            assert!(!spec.name.is_empty(), "{} 缺少名称", spec.id);
            assert!(!spec.engine.is_empty(), "{} 缺少引擎", spec.id);
        }
    }

    #[test]
    fn breeze_spec_is_wired_to_hub_repo() {
        let file = parse(DEFAULT_CATALOG);
        let breeze = file
            .models
            .iter()
            .find(|m| m.id == "breeze-tts-2")
            .expect("breeze-tts-2 存在");
        assert_eq!(breeze.repo, "BreezeBlue/Breeze-TTS-2");
        assert_eq!(breeze.engine, "hf-transformers");
        assert!(breeze.extras.iter().any(|e| e == "hf"));
        assert_eq!(
            breeze.repo_cache_dir().as_deref(),
            Some("models--BreezeBlue--Breeze-TTS-2")
        );
    }

    #[test]
    fn coqui_models_are_registered() {
        let file = parse(DEFAULT_CATALOG);
        let xtts = file
            .models
            .iter()
            .find(|m| m.id == "xtts-v2")
            .expect("xtts-v2 存在");
        // coqui 的权重是 model.pth，不能交给 hf-transformers 引擎
        assert_eq!(xtts.engine, "coqui");
        assert_eq!(xtts.repo, "coqui/XTTS-v2");
        assert!(xtts.extras.iter().any(|e| e == "coqui"));
        assert_eq!(xtts.sample_rate, 24000);
        assert_eq!(
            xtts.repo_cache_dir().as_deref(),
            Some("models--coqui--XTTS-v2")
        );

        // YourTTS 没有 HF 仓库，权重走 coqui 官方 release，由引擎自己下
        let your = file
            .models
            .iter()
            .find(|m| m.id == "your-tts")
            .expect("your-tts 存在");
        assert_eq!(your.engine, "coqui");
        assert!(your.repo.is_empty(), "YourTTS 不该配 HF repo");
        assert!(your.extras.iter().any(|e| e == "coqui"));
        assert!(
            your.tags.iter().any(|t| t == "non-commercial"),
            "YourTTS 是 CC BY-NC-ND，要在标签里标出来"
        );
    }

    #[test]
    fn unknown_engine_fields_are_optional() {
        let file = parse(
            r#"
[[models]]
id = "demo"
name = "Demo"
engine = "mock"
"#,
        );
        let spec = &file.models[0];
        assert!(spec.voices.is_empty());
        assert_eq!(spec.options_json(), serde_json::json!({}));
        assert!(spec.repo_cache_dir().is_none());
    }
}
