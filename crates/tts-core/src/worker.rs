//! python worker 子进程 + JSONL 协议。
//!
//! 协议（每行一个 JSON）：
//! ```text
//! 请求  {"id":"1","cmd":"load"}
//!      {"id":"2","cmd":"synthesize","text":"...","voice":"xx","speed":1.0}
//!      {"id":"3","cmd":"prefetch"} / {"cmd":"shutdown"} / {"cmd":"voices"}
//! 回复  {"id":"1","type":"result","ok":true,"voices":[...]}
//!      {"id":"2","type":"error","message":"..."}
//! 异步  {"type":"log","level":"info","message":"..."}
//!      {"type":"progress","stage":"download","percent":42.0,"message":"..."}
//! ```

use std::collections::HashMap;
use std::process::Stdio;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use anyhow::{anyhow, bail, Context, Result};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use tokio::io::{AsyncBufReadExt, AsyncWriteExt, BufReader};
use tokio::process::Child;
use tokio::sync::{oneshot, Mutex as AsyncMutex};

use crate::env::PythonEnv;
use crate::events::EventBus;
use crate::models::ModelSpec;
use crate::paths::Paths;

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WorkerState {
    pub running: bool,
    pub ready: bool,
    pub pid: Option<u32>,
    pub model: String,
    pub voices: Vec<String>,
    pub message: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SynthOptions {
    pub text: String,
    #[serde(default)]
    pub voice: Option<String>,
    #[serde(default = "default_speed")]
    pub speed: f32,
    #[serde(default)]
    pub format: Option<String>,
    /// 透传字段（例如参考音频、情感标签）。
    #[serde(default)]
    pub extra: Option<Value>,
}

fn default_speed() -> f32 {
    1.0
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SynthResult {
    pub audio_path: String,
    pub sample_rate: u32,
    pub duration_ms: u64,
    #[serde(default)]
    pub meta: Value,
}

pub struct Worker {
    pub model_id: String,
    pub engine: String,
    pub pid: Option<u32>,
    stdin: Arc<AsyncMutex<tokio::process::ChildStdin>>,
    child: Arc<AsyncMutex<Child>>,
    pending: Arc<Mutex<HashMap<String, oneshot::Sender<Value>>>>,
    pub state: Arc<Mutex<WorkerState>>,
    events: EventBus,
    seq: AtomicU64,
}

impl Worker {
    pub fn source(&self) -> String {
        self.model_id.to_string()
    }

    pub async fn spawn(
        spec: &ModelSpec,
        env: &PythonEnv,
        paths: &Paths,
        events: EventBus,
        hf_endpoint: Option<String>,
    ) -> Result<Arc<Worker>> {
        if !env.venv_python().exists() {
            bail!("python 环境未就绪：{} 不存在", env.venv_python().display());
        }
        let mut cmd = env.worker_command(spec, paths, hf_endpoint.as_deref());
        cmd.stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped());

        events.log(&spec.id, "info", format!("启动 worker：{}", spec.id));
        let mut child = cmd
            .spawn()
            .with_context(|| format!("启动 worker 失败（{}）", env.venv_python().display()))?;
        let pid = child.id();
        let stdin = child
            .stdin
            .take()
            .ok_or_else(|| anyhow!("无法获取 worker stdin"))?;
        let stdout = child
            .stdout
            .take()
            .ok_or_else(|| anyhow!("无法获取 worker stdout"))?;
        let stderr = child
            .stderr
            .take()
            .ok_or_else(|| anyhow!("无法获取 worker stderr"))?;

        let state = Arc::new(Mutex::new(WorkerState {
            running: true,
            ready: false,
            pid,
            model: spec.id.clone(),
            voices: spec.voices.iter().map(|v| v.id.clone()).collect(),
            message: None,
        }));

        let worker = Arc::new(Worker {
            model_id: spec.id.clone(),
            engine: spec.engine.clone(),
            pid,
            stdin: Arc::new(AsyncMutex::new(stdin)),
            child: Arc::new(AsyncMutex::new(child)),
            pending: Arc::new(Mutex::new(HashMap::new())),
            state,
            events: events.clone(),
            seq: AtomicU64::new(1),
        });

        // stdout：协议消息
        {
            let this = worker.clone();
            tokio::spawn(async move {
                let mut lines = BufReader::new(stdout).lines();
                loop {
                    match lines.next_line().await {
                        Ok(Some(line)) => this.handle_line(&line),
                        Ok(None) => break,
                        Err(err) => {
                            this.events
                                .warn(&this.source(), format!("读取 stdout 出错: {err}"));
                            break;
                        }
                    }
                }
                this.mark_exited();
            });
        }

        // stderr：普通日志
        {
            let events = events.clone();
            let source = spec.id.clone();
            tokio::spawn(async move {
                let mut lines = BufReader::new(stderr).lines();
                while let Ok(Some(line)) = lines.next_line().await {
                    events.log(&source, "stderr", line);
                }
            });
        }

        Ok(worker)
    }

    fn mark_exited(&self) {
        {
            let mut st = self.state.lock().unwrap();
            st.running = false;
            st.ready = false;
        }
        self.events
            .status(&self.model_id, "idle", Some("worker 已退出".into()));
        // 唤醒所有等待者
        let pending = std::mem::take(&mut *self.pending.lock().unwrap());
        for (_, tx) in pending {
            let _ = tx.send(json!({"type":"error","message":"worker 已退出"}));
        }
    }

    fn handle_line(&self, line: &str) {
        let line = line.trim();
        if line.is_empty() {
            return;
        }
        let Ok(value) = serde_json::from_str::<Value>(line) else {
            self.events.log(&self.source(), "stdout", line);
            return;
        };

        let kind = value.get("type").and_then(|v| v.as_str()).unwrap_or("");

        let id = value
            .get("id")
            .and_then(|v| {
                v.as_str()
                    .map(str::to_string)
                    .or_else(|| v.as_u64().map(|n| n.to_string()))
            })
            .filter(|_| kind == "result" || kind == "error");

        if let Some(id) = id {
            if let Some(tx) = self.pending.lock().unwrap().remove(&id) {
                let _ = tx.send(value);
            }
            return;
        }

        match kind {
            "log" => {
                let level = value
                    .get("level")
                    .and_then(|v| v.as_str())
                    .unwrap_or("info")
                    .to_string();
                let message = value
                    .get("message")
                    .and_then(|v| v.as_str())
                    .unwrap_or("")
                    .to_string();
                self.events.log(&self.source(), &level, message);
            }
            "progress" => {
                let stage = value
                    .get("stage")
                    .and_then(|v| v.as_str())
                    .unwrap_or("progress")
                    .to_string();
                let percent = value.get("percent").and_then(|v| v.as_f64());
                let message = value
                    .get("message")
                    .and_then(|v| v.as_str())
                    .unwrap_or("")
                    .to_string();
                let bytes = parse_progress_bytes(&value);
                self.events
                    .progress_bytes(&self.source(), &stage, percent, message, bytes);
            }
            "ready" => {
                let voices = value
                    .get("voices")
                    .and_then(|v| v.as_array())
                    .map(|arr| {
                        arr.iter()
                            .filter_map(|v| v.as_str().map(str::to_string))
                            .collect::<Vec<_>>()
                    })
                    .unwrap_or_default();
                let mut st = self.state.lock().unwrap();
                st.ready = true;
                if !voices.is_empty() {
                    st.voices = voices;
                }
            }
            _ => self.events.log(&self.source(), "stdout", line),
        }
    }

    pub fn is_alive(&self) -> bool {
        self.state.lock().map(|s| s.running).unwrap_or(false)
    }

    pub fn snapshot(&self) -> WorkerState {
        self.state.lock().map(|s| s.clone()).unwrap_or_default()
    }

    async fn request(&self, mut payload: Value, timeout: Duration) -> Result<Value> {
        let id = self.seq.fetch_add(1, Ordering::SeqCst).to_string();
        let (tx, rx) = oneshot::channel();
        self.pending.lock().unwrap().insert(id.clone(), tx);
        payload["id"] = Value::String(id.clone());
        let line = format!(
            "{}\n",
            serde_json::to_string(&payload).context("序列化 worker 请求失败")?
        );

        {
            let mut stdin = self.stdin.lock().await;
            stdin
                .write_all(line.as_bytes())
                .await
                .context("写入 worker 失败（进程可能已退出）")?;
            stdin.flush().await.ok();
        }

        match tokio::time::timeout(timeout, rx).await {
            Ok(Ok(value)) => {
                if value.get("type").and_then(|v| v.as_str()) == Some("error") {
                    let msg = value
                        .get("message")
                        .and_then(|v| v.as_str())
                        .unwrap_or("worker 执行出错")
                        .to_string();
                    bail!("{msg}");
                }
                Ok(value)
            }
            Ok(Err(_)) => bail!("worker 通道已关闭"),
            Err(_) => {
                self.pending.lock().unwrap().remove(&id);
                bail!("worker 响应超时")
            }
        }
    }

    pub async fn load(&self) -> Result<Value> {
        let value = self
            .request(json!({"cmd":"load"}), Duration::from_secs(1800))
            .await?;
        // 以 load 结果为准标记就绪（worker 也可能额外发 ready 事件）
        let voices = value
            .get("voices")
            .and_then(|v| v.as_array())
            .map(|arr| {
                arr.iter()
                    .filter_map(|v| v.as_str().map(str::to_string))
                    .collect::<Vec<_>>()
            })
            .unwrap_or_default();
        if let Ok(mut st) = self.state.lock() {
            st.ready = true;
            st.message = None;
            if !voices.is_empty() {
                st.voices = voices;
            }
        }
        Ok(value)
    }

    pub async fn prefetch(&self) -> Result<Value> {
        self.request(json!({"cmd":"prefetch"}), Duration::from_secs(3600))
            .await
    }

    pub async fn list_voices(&self) -> Result<Value> {
        self.request(json!({"cmd":"voices"}), Duration::from_secs(30))
            .await
    }

    pub async fn synthesize(&self, opts: &SynthOptions) -> Result<SynthResult> {
        let payload = serde_json::to_value(opts).context("序列化合成请求失败")?;
        let mut req = payload;
        req["cmd"] = Value::String("synthesize".into());
        let value = self
            .request(req, Duration::from_secs(1800))
            .await
            .with_context(|| format!("模型 {} 合成失败", self.model_id))?;
        serde_json::from_value(value).context("解析合成结果失败")
    }

    pub async fn shutdown(&self) {
        let _ = self
            .request(json!({"cmd":"shutdown"}), Duration::from_secs(10))
            .await;
        self.kill().await;
    }

    pub async fn kill(&self) {
        let mut child = self.child.lock().await;
        let _ = child.start_kill();
        let _ = tokio::time::timeout(Duration::from_secs(5), child.wait()).await;
        let mut st = self.state.lock().unwrap();
        st.running = false;
        st.ready = false;
    }
}

/// 把 worker 的 `progress` 事件里的 `bytes*` 字段解析成结构化进度。
///
/// Python 侧一次上报齐全（总字节 / 文件数 / 当前文件名 / 单文件字节），
/// 这里只做透传，避免 Rust / Go 各算一遍。
fn parse_progress_bytes(value: &Value) -> Option<crate::events::ProgressBytes> {
    let num = |key: &str| value.get(key).and_then(|v| v.as_u64());
    if num("bytes").is_none() && num("total_bytes").is_none() {
        return None;
    }
    let file = value
        .get("file")
        .and_then(|v| v.as_str())
        .filter(|s| !s.is_empty())
        .map(str::to_string);
    Some(crate::events::ProgressBytes {
        done: num("bytes").unwrap_or(0),
        total: num("total_bytes").unwrap_or(0),
        files_done: num("files_done").unwrap_or(0) as u32,
        files_total: num("files_total").unwrap_or(0) as u32,
        file,
        file_done: num("file_bytes").unwrap_or(0),
        file_total: num("file_total_bytes").unwrap_or(0),
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn progress_bytes_carry_current_file() {
        let value = json!({
            "type": "progress",
            "stage": "download",
            "percent": 42.0,
            "message": "3.6 GiB / 7.5 GiB",
            "bytes": 3_865_470_566u64,
            "total_bytes": 8_053_063_680u64,
            "files_done": 3,
            "files_total": 12,
            "file": "model-00001-of-00002.safetensors",
            "file_bytes": 536_870_912u64,
            "file_total_bytes": 1_073_741_824u64
        });
        let got = parse_progress_bytes(&value).expect("应解析出结构化进度");
        assert_eq!(got.files_done, 3);
        assert_eq!(got.files_total, 12);
        assert_eq!(
            got.file.as_deref(),
            Some("model-00001-of-00002.safetensors")
        );
        assert_eq!(got.file_done, 536_870_912);
        assert_eq!(got.file_total, 1_073_741_824);
    }

    #[test]
    fn empty_file_name_becomes_none() {
        let value = json!({"bytes": 1, "total_bytes": 2, "file": ""});
        let got = parse_progress_bytes(&value).expect("空文件名也要保留总进度");
        assert!(got.file.is_none());
        assert_eq!(got.file_done, 0);
    }

    #[test]
    fn progress_without_bytes_is_none() {
        let value = json!({"type": "progress", "percent": 10.0});
        assert!(parse_progress_bytes(&value).is_none());
    }
}
