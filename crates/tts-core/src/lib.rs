//! tts-core —— 模型注册表、内置 Python 运行时、worker 进程管理。
//!
//! 分层：
//! - [`paths`]   运行时目录布局（数据目录 / 模型缓存 / venv / 输出音频）
//! - [`history`] 生成记录（产物目录里的音频 + sidecar）
//! - [`models`]  模型清单（`config/models.toml`，编译期内置一份默认值）
//! - [`assets`]  把 `python/` 源码打包进二进制，"内置 python 环境"的第一步
//! - [`env`]     Python 虚拟环境（uv 优先，回退 venv+pip）
//! - [`worker`]  以 JSONL 协议驱动的 python 子进程
//! - [`hub`]     HuggingFace Hub 元数据探测
//! - [`core`]    门面：列表 / 准备 / 切换 / 合成

pub mod assets;
pub mod core;
pub mod env;
pub mod events;
pub mod history;
pub mod hub;
pub mod models;
pub mod paths;
pub mod python;
pub mod worker;

pub use core::{Core, ModelInfo, ModelRuntime, SynthRequest, SynthResponse};
pub use env::EnvStatus;
pub use events::{Event, EventBus};
pub use history::{HistoryEntry, HistoryMeta};
pub use models::{ModelSpec, Voice};
pub use paths::{Layout, Paths};
pub use python::{Interpreter, PythonManager, PythonReport};
pub use worker::WorkerState;
