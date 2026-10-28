//! HuggingFace Hub 元数据探测。
//!
//! 由于模型仓库可能不存在 / 需要授权 / 被镜像代理，这里把探测结果建模成
//! “可选信息”而不是硬失败：UI 上会明确显示“探测失败”和原因。

use std::time::Duration;

use anyhow::{Context, Result};
use serde::{Deserialize, Serialize};
use serde_json::Value;

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct RepoInfo {
    pub repo: String,
    pub exists: bool,
    pub reachable: bool,
    pub endpoint: String,
    pub pipeline_tag: Option<String>,
    pub library_name: Option<String>,
    pub tags: Vec<String>,
    pub files: Vec<RepoFile>,
    pub total_bytes: u64,
    pub downloads: u64,
    pub likes: u64,
    pub last_modified: Option<String>,
    pub gated: bool,
    pub private: bool,
    pub error: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RepoFile {
    pub name: String,
    pub bytes: Option<u64>,
}

impl RepoInfo {
    pub fn failure(repo: &str, endpoint: &str, err: impl Into<String>) -> Self {
        Self {
            repo: repo.to_string(),
            exists: false,
            reachable: false,
            endpoint: endpoint.to_string(),
            error: Some(err.into()),
            ..Default::default()
        }
    }

    /// 粗略判断仓库结构，给 UI 一个“像什么模型”的提示。
    pub fn structure_hint(&self) -> String {
        let has = |pat: &str| self.files.iter().any(|f| f.name.contains(pat));
        if has(".gguf") {
            "GGUF 权重".into()
        } else if has(".onnx") {
            "ONNX 权重".into()
        } else if has("modeling_") || has("config.json") {
            "transformers 权重".into()
        } else if has(".safetensors") || has(".bin") {
            "PyTorch 权重".into()
        } else {
            "未知结构".into()
        }
    }
}

#[derive(Clone)]
pub struct HfClient {
    endpoint: String,
    http: reqwest::Client,
}

impl Default for HfClient {
    fn default() -> Self {
        Self::new()
    }
}

impl HfClient {
    pub fn new() -> Self {
        let endpoint = std::env::var("HF_ENDPOINT")
            .ok()
            .filter(|e| !e.trim().is_empty())
            .unwrap_or_else(|| "https://huggingface.co".to_string());
        let http = reqwest::Client::builder()
            .timeout(Duration::from_secs(12))
            .user_agent("tts-manager/0.1 (+rust)")
            .build()
            .unwrap_or_default();
        Self { endpoint, http }
    }

    pub fn endpoint(&self) -> &str {
        &self.endpoint
    }

    pub async fn model_info(&self, repo: &str) -> Result<RepoInfo> {
        if repo.trim().is_empty() {
            return Ok(RepoInfo::default());
        }
        let url = format!(
            "{}/api/models/{}?blobs=true",
            self.endpoint.trim_end_matches('/'),
            repo
        );
        let resp = match self.http.get(&url).send().await {
            Ok(r) => r,
            Err(e) => {
                return Ok(RepoInfo::failure(
                    repo,
                    &self.endpoint,
                    format!("网络错误: {e}"),
                ))
            }
        };

        let status = resp.status();
        if status.as_u16() == 404 {
            return Ok(RepoInfo::failure(
                repo,
                &self.endpoint,
                "仓库不存在或不可见（404）",
            ));
        }
        if !status.is_success() {
            return Ok(RepoInfo::failure(
                repo,
                &self.endpoint,
                format!("Hub 返回 HTTP {status}"),
            ));
        }

        let body: Value = resp
            .json()
            .await
            .with_context(|| format!("解析 Hub 响应失败: {repo}"))?;

        Ok(Self::parse(repo, &self.endpoint, &body))
    }

    fn parse(repo: &str, endpoint: &str, body: &Value) -> RepoInfo {
        let strings = |key: &str| -> Vec<String> {
            body.get(key)
                .and_then(|v| v.as_array())
                .map(|arr| {
                    arr.iter()
                        .filter_map(|v| v.as_str().map(|s| s.to_string()))
                        .collect()
                })
                .unwrap_or_default()
        };

        let mut files = Vec::new();
        let mut total = 0u64;
        if let Some(siblings) = body.get("siblings").and_then(|v| v.as_array()) {
            for sib in siblings {
                let name = sib
                    .get("rfilename")
                    .or_else(|| sib.get("path"))
                    .and_then(|v| v.as_str())
                    .unwrap_or_default()
                    .to_string();
                if name.is_empty() {
                    continue;
                }
                let bytes = sib.get("size").and_then(|v| v.as_u64());
                if let Some(b) = bytes {
                    total += b;
                }
                files.push(RepoFile { name, bytes });
            }
        }

        RepoInfo {
            repo: repo.to_string(),
            exists: true,
            reachable: true,
            endpoint: endpoint.to_string(),
            pipeline_tag: body
                .get("pipeline_tag")
                .and_then(|v| v.as_str())
                .map(|s| s.to_string()),
            library_name: body
                .get("library_name")
                .and_then(|v| v.as_str())
                .map(|s| s.to_string()),
            tags: strings("tags"),
            files,
            total_bytes: total,
            downloads: body.get("downloads").and_then(|v| v.as_u64()).unwrap_or(0),
            likes: body.get("likes").and_then(|v| v.as_u64()).unwrap_or(0),
            last_modified: body
                .get("lastModified")
                .and_then(|v| v.as_str())
                .map(|s| s.to_string()),
            gated: body
                .get("gated")
                .map(|v| !v.is_null() && v != &Value::Bool(false))
                .unwrap_or(false),
            private: body
                .get("private")
                .and_then(|v| v.as_bool())
                .unwrap_or(false),
            error: None,
        }
    }
}
