use std::collections::VecDeque;
use std::sync::{Arc, Mutex};

use serde::{Deserialize, Serialize};
use tokio::sync::broadcast;

/// 统一事件模型，同时用于：进程内日志、SSE 推送给前端、CLI 打印。
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
pub enum Event {
    Log {
        ts: u64,
        source: String,
        level: String,
        message: String,
    },
    Progress {
        ts: u64,
        source: String,
        stage: String,
        percent: Option<f64>,
        message: String,
        /// 带字节数的进度（下载权重时），UI 用它画确定的进度条。
        #[serde(default, skip_serializing_if = "Option::is_none")]
        bytes: Option<ProgressBytes>,
    },
    /// 模型状态变化：idle | preparing | ready | running | error
    Status {
        ts: u64,
        model: String,
        state: String,
        message: Option<String>,
    },
    /// python 环境状态变化：missing | installing | ready | error
    Env {
        ts: u64,
        state: String,
        message: String,
    },
}

/// 下载/加载进度的结构化细节。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ProgressBytes {
    #[serde(default)]
    pub done: u64,
    #[serde(default)]
    pub total: u64,
    #[serde(default)]
    pub files_done: u32,
    #[serde(default)]
    pub files_total: u32,
    /// 当前正在下的文件名（worker 挂在 tqdm 子类上的真文件名）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub file: Option<String>,
    /// 当前这个文件已经下了多少字节 / 一共多少字节。
    #[serde(default)]
    pub file_done: u64,
    #[serde(default)]
    pub file_total: u64,
}

fn now_ms() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_millis() as u64)
        .unwrap_or(0)
}

#[derive(Clone)]
pub struct EventBus {
    tx: broadcast::Sender<Event>,
    ring: Arc<Mutex<VecDeque<Event>>>,
    capacity: usize,
}

impl Default for EventBus {
    fn default() -> Self {
        Self::new(500)
    }
}

impl EventBus {
    pub fn new(ring_capacity: usize) -> Self {
        let (tx, _rx) = broadcast::channel(1024);
        Self {
            tx,
            ring: Arc::new(Mutex::new(VecDeque::with_capacity(ring_capacity))),
            capacity: ring_capacity,
        }
    }

    pub fn subscribe(&self) -> broadcast::Receiver<Event> {
        self.tx.subscribe()
    }

    pub fn recent(&self, n: usize) -> Vec<Event> {
        let ring = self.ring.lock().unwrap();
        let skip = ring.len().saturating_sub(n);
        ring.iter().skip(skip).cloned().collect()
    }

    pub fn emit(&self, ev: Event) {
        {
            let mut ring = self.ring.lock().unwrap();
            // 下载进度每秒好几条：环形缓冲只保留每个 (source, stage) 的最新一条，
            // 否则真日志会被进度挤掉。SSE 订阅者不受影响，仍能收到每一条。
            if let Event::Progress { source, stage, .. } = &ev {
                if let Some(pos) = ring.iter().rposition(|e| {
                    matches!(e, Event::Progress { source: s, stage: st, .. } if s == source && st == stage)
                }) {
                    ring.remove(pos);
                }
            }
            if ring.len() == self.capacity {
                ring.pop_front();
            }
            ring.push_back(ev.clone());
        }
        let _ = self.tx.send(ev);
    }

    pub fn log(&self, source: &str, level: &str, message: impl Into<String>) {
        self.emit(Event::Log {
            ts: now_ms(),
            source: source.to_string(),
            level: level.to_string(),
            message: message.into(),
        });
    }

    pub fn info(&self, source: &str, message: impl Into<String>) {
        self.log(source, "info", message);
    }

    pub fn warn(&self, source: &str, message: impl Into<String>) {
        self.log(source, "warn", message);
    }

    pub fn error(&self, source: &str, message: impl Into<String>) {
        self.log(source, "error", message);
    }

    pub fn progress(
        &self,
        source: &str,
        stage: &str,
        percent: Option<f64>,
        message: impl Into<String>,
    ) {
        self.progress_bytes(source, stage, percent, message, None);
    }

    pub fn progress_bytes(
        &self,
        source: &str,
        stage: &str,
        percent: Option<f64>,
        message: impl Into<String>,
        bytes: Option<ProgressBytes>,
    ) {
        self.emit(Event::Progress {
            ts: now_ms(),
            source: source.to_string(),
            stage: stage.to_string(),
            percent,
            message: message.into(),
            bytes,
        });
    }

    pub fn status(&self, model: &str, state: &str, message: Option<String>) {
        self.emit(Event::Status {
            ts: now_ms(),
            model: model.to_string(),
            state: state.to_string(),
            message,
        });
    }

    pub fn env(&self, state: &str, message: impl Into<String>) {
        self.emit(Event::Env {
            ts: now_ms(),
            state: state.to_string(),
            message: message.into(),
        });
    }
}
