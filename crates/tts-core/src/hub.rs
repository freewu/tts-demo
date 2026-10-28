//! HuggingFace Hub 元数据探测。
//!
//! 由于模型仓库可能不存在 / 需要授权 / 被镜像代理，这里把探测结果建模成
//! “可选信息”而不是硬失败：UI 上会明确显示“探测失败”和原因。
//!
//! 端点解析：显式给了 `HF_ENDPOINT` 就只认它；否则先试官方站，网络不通
//! （或 5xx / 429）时自动退到 `hf-mirror.com`，并把真正通的端点记住 ——
//! 后面下载权重（python worker 读同一个环境变量）也走这个端点。

use std::future::Future;
use std::pin::Pin;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use anyhow::Result;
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

/// 官方站。
pub const DEFAULT_ENDPOINT: &str = "https://huggingface.co";

/// 官方站不通时的镜像（同一个 API 形状，`/api/models/...` 也支持）。
pub const MIRROR_ENDPOINT: &str = "https://hf-mirror.com";

/// 端点候选：显式的 `HF_ENDPOINT` 优先，否则「官方站 → 镜像」。
fn resolve_candidates(explicit: Option<String>) -> Vec<String> {
    if let Some(explicit) = explicit {
        let trimmed = explicit.trim().trim_end_matches('/');
        if !trimmed.is_empty() {
            return vec![trimmed.to_string()];
        }
    }
    vec![DEFAULT_ENDPOINT.to_string(), MIRROR_ENDPOINT.to_string()]
}

type ProbeFuture = Pin<Box<dyn Future<Output = Probe> + Send>>;

/// 这个状态码值得换个端点再试吗？404/401/403 换镜像也不会变好。
fn retryable(status: u16) -> bool {
    !matches!(status, 200..=299 | 401 | 403 | 404)
}

/// 一次探测的结论。
enum Probe {
    /// 有定论了（成功 / 404 / 401…），换端点也没用。
    Final(RepoInfo),
    /// 网络错误、5xx、429：值得换下一个端点再试。
    Retry(RepoInfo),
}

#[derive(Clone)]
pub struct HfClient {
    /// 当前认定能用的端点（探测成功后会自动切到真正通的那个）。
    endpoint: Arc<Mutex<String>>,
    candidates: Arc<Vec<String>>,
    http: reqwest::Client,
}

impl Default for HfClient {
    fn default() -> Self {
        Self::new()
    }
}

impl HfClient {
    pub fn new() -> Self {
        Self::with_candidates(resolve_candidates(std::env::var("HF_ENDPOINT").ok()))
    }

    fn with_candidates(candidates: Vec<String>) -> Self {
        let endpoint = candidates
            .first()
            .cloned()
            .unwrap_or_else(|| DEFAULT_ENDPOINT.into());
        let http = reqwest::Client::builder()
            .timeout(Duration::from_secs(12))
            .user_agent("tts-manager/0.1 (+rust)")
            .build()
            .unwrap_or_default();
        Self {
            endpoint: Arc::new(Mutex::new(endpoint)),
            candidates: Arc::new(candidates),
            http,
        }
    }

    /// 当前在用的端点。
    pub fn endpoint(&self) -> String {
        self.endpoint
            .lock()
            .map(|e| e.clone())
            .unwrap_or_else(|_| DEFAULT_ENDPOINT.to_string())
    }

    /// 除了当前端点，还有哪些备选（给日志和 UI 提示用）。
    pub fn candidates(&self) -> Vec<String> {
        self.candidates.as_ref().clone()
    }

    pub async fn model_info(&self, repo: &str) -> Result<RepoInfo> {
        if repo.trim().is_empty() {
            return Ok(RepoInfo::default());
        }
        let client = self.clone();
        let info = self
            .probe_endpoints(repo, move |repo, endpoint| {
                let client = client.clone();
                let repo = repo.to_string();
                let endpoint = endpoint.to_string();
                Box::pin(async move { client.query(&repo, &endpoint).await }) as ProbeFuture
            })
            .await;
        Ok(info)
    }

    /// 逐个端点试，直到有定论。取数方式由调用方给（测试里塞假的，不碰网络）。
    async fn probe_endpoints<F>(&self, repo: &str, mut fetch: F) -> RepoInfo
    where
        F: FnMut(&str, &str) -> ProbeFuture,
    {
        let mut last: Option<RepoInfo> = None;
        for endpoint in self.candidates.iter() {
            match fetch(repo, endpoint).await {
                Probe::Final(info) => {
                    self.remember(endpoint);
                    return info;
                }
                Probe::Retry(info) => last = Some(info),
            }
        }
        last.unwrap_or_else(|| RepoInfo::failure(repo, &self.endpoint(), "没有可用的 Hub 端点"))
    }

    /// 记住真正通的那个端点：后面 worker 下载权重也用它。
    fn remember(&self, endpoint: &str) {
        if let Ok(mut current) = self.endpoint.lock() {
            if current.as_str() != endpoint {
                *current = endpoint.to_string();
            }
        }
    }

    async fn query(&self, repo: &str, endpoint: &str) -> Probe {
        let url = format!(
            "{}/api/models/{}?blobs=true",
            endpoint.trim_end_matches('/'),
            repo
        );
        let resp = match self.http.get(&url).send().await {
            Ok(r) => r,
            Err(e) => {
                return Probe::Retry(RepoInfo::failure(repo, endpoint, format!("网络错误: {e}")))
            }
        };

        let status = resp.status();
        if !status.is_success() && !retryable(status.as_u16()) {
            // 404 说明仓库真不存在，401/403 是需要授权：换镜像也不会变好。
            let reason = match status.as_u16() {
                404 => "仓库不存在或不可见（404）".to_string(),
                401 | 403 => format!("仓库需要授权（HTTP {status}）"),
                _ => format!("Hub 返回 HTTP {status}"),
            };
            return Probe::Final(RepoInfo::failure(repo, endpoint, reason));
        }
        if !status.is_success() {
            return Probe::Retry(RepoInfo::failure(
                repo,
                endpoint,
                format!("Hub 返回 HTTP {status}"),
            ));
        }

        match resp.json::<Value>().await {
            Ok(body) => Probe::Final(Self::parse(repo, endpoint, &body)),
            Err(e) => Probe::Retry(RepoInfo::failure(
                repo,
                endpoint,
                format!("解析 Hub 响应失败: {e}"),
            )),
        }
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

#[cfg(test)]
mod tests {
    use super::*;

    fn client(first: &str, second: &str) -> HfClient {
        HfClient::with_candidates(vec![first.to_string(), second.to_string()])
    }

    fn ok(repo: &str, endpoint: &str) -> RepoInfo {
        RepoInfo {
            repo: repo.into(),
            exists: true,
            reachable: true,
            endpoint: endpoint.into(),
            ..Default::default()
        }
    }

    #[test]
    fn candidates_default_to_official_then_mirror() {
        assert_eq!(
            resolve_candidates(None),
            vec![DEFAULT_ENDPOINT.to_string(), MIRROR_ENDPOINT.to_string()]
        );
    }

    #[test]
    fn explicit_endpoint_wins_and_loses_the_slash() {
        assert_eq!(
            resolve_candidates(Some("  https://hf-mirror.com/  ".into())),
            vec!["https://hf-mirror.com".to_string()]
        );
        // 空白等于没说
        assert_eq!(resolve_candidates(Some("   ".into())).len(), 2);
    }

    #[test]
    fn only_transient_failures_are_worth_another_endpoint() {
        for code in [500, 502, 503, 504, 429] {
            assert!(retryable(code), "HTTP {code} 应该换端点再试");
        }
        for code in [200, 204, 401, 403, 404] {
            assert!(!retryable(code), "HTTP {code} 换端点也没用");
        }
    }

    #[tokio::test]
    async fn falls_back_to_the_mirror_and_remembers_it() {
        let hub = client(DEFAULT_ENDPOINT, MIRROR_ENDPOINT);
        let seen = Arc::new(Mutex::new(Vec::new()));
        let log = seen.clone();

        let info = hub
            .probe_endpoints("a/b", move |repo, endpoint| {
                log.lock().unwrap().push(endpoint.to_string());
                let (repo, endpoint) = (repo.to_string(), endpoint.to_string());
                Box::pin(async move {
                    if endpoint == MIRROR_ENDPOINT {
                        Probe::Final(ok(&repo, &endpoint))
                    } else {
                        Probe::Retry(RepoInfo::failure(&repo, &endpoint, "网络错误"))
                    }
                }) as ProbeFuture
            })
            .await;

        assert_eq!(
            *seen.lock().unwrap(),
            vec![DEFAULT_ENDPOINT, MIRROR_ENDPOINT]
        );
        assert!(info.reachable);
        assert_eq!(hub.endpoint(), MIRROR_ENDPOINT, "记住真正通的那个端点");
        assert_eq!(hub.candidates().len(), 2, "备选清单本身不变");
    }

    #[tokio::test]
    async fn official_endpoint_answered_means_no_mirror_traffic() {
        let hub = client(DEFAULT_ENDPOINT, MIRROR_ENDPOINT);
        let seen = Arc::new(Mutex::new(Vec::new()));
        let log = seen.clone();

        let info = hub
            .probe_endpoints("a/b", move |repo, endpoint| {
                log.lock().unwrap().push(endpoint.to_string());
                let (repo, endpoint) = (repo.to_string(), endpoint.to_string());
                Box::pin(async move { Probe::Final(ok(&repo, &endpoint)) }) as ProbeFuture
            })
            .await;

        assert_eq!(*seen.lock().unwrap(), vec![DEFAULT_ENDPOINT]);
        assert!(info.exists);
        assert_eq!(hub.endpoint(), DEFAULT_ENDPOINT);
    }

    #[tokio::test]
    async fn a_missing_repo_does_not_fall_back() {
        let hub = client(DEFAULT_ENDPOINT, MIRROR_ENDPOINT);
        let seen = Arc::new(Mutex::new(Vec::new()));
        let log = seen.clone();

        let info = hub
            .probe_endpoints("nope/nope", move |repo, endpoint| {
                log.lock().unwrap().push(endpoint.to_string());
                let (repo, endpoint) = (repo.to_string(), endpoint.to_string());
                Box::pin(async move {
                    Probe::Final(RepoInfo::failure(
                        &repo,
                        &endpoint,
                        "仓库不存在或不可见（404）",
                    ))
                }) as ProbeFuture
            })
            .await;

        assert_eq!(
            *seen.lock().unwrap(),
            vec![DEFAULT_ENDPOINT],
            "404 别去麻烦镜像"
        );
        assert!(!info.exists);
        assert_eq!(hub.endpoint(), DEFAULT_ENDPOINT);
    }

    #[tokio::test]
    async fn every_endpoint_down_reports_the_last_error() {
        let hub = client(DEFAULT_ENDPOINT, MIRROR_ENDPOINT);

        let info = hub
            .probe_endpoints("a/b", |repo, endpoint| {
                let (repo, endpoint) = (repo.to_string(), endpoint.to_string());
                Box::pin(async move {
                    Probe::Retry(RepoInfo::failure(
                        &repo,
                        &endpoint,
                        format!("{endpoint} 不通"),
                    ))
                }) as ProbeFuture
            })
            .await;

        assert!(!info.reachable);
        assert!(
            info.error.unwrap_or_default().contains(MIRROR_ENDPOINT),
            "两个都不通时要报最后一个（用户最后一次尝试）"
        );
    }
}
