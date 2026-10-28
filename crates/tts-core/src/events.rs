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
        self.emit(Event::Progress {
            ts: now_ms(),
            source: source.to_string(),
            stage: stage.to_string(),
            percent,
            message: message.into(),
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
