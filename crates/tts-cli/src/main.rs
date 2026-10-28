//! `tts` 命令行：列表 / 环境 / 准备 / 激活 / 合成 / 起服务。

use std::path::PathBuf;
use std::sync::Arc;

use anyhow::{Context, Result};
use clap::{Parser, Subcommand};
use tts_core::{Core, Event};

#[derive(Parser, Debug)]
#[command(name = "tts", version, about = "TTS Manager CLI")]
struct Cli {
    /// 数据目录（默认 ~/.local/share/tts-manager 或 %APPDATA%\\tts-manager）
    #[arg(long, global = true, env = "TTS_HOME")]
    data_dir: Option<PathBuf>,

    /// 打印后台日志
    #[arg(long, global = true, default_value_t = true)]
    verbose: bool,

    #[command(subcommand)]
    command: Command,
}

#[derive(Subcommand, Debug)]
enum Command {
    /// 列出模型
    List {
        /// 重新探测 HuggingFace
        #[arg(long)]
        refresh: bool,
    },
    /// 查看/安装 python 环境
    Env {
        /// 执行安装
        #[arg(long)]
        setup: bool,
        /// 只安装该模型需要的依赖
        #[arg(long)]
        model: Option<String>,
    },
    /// 准备模型：装依赖 + 下载权重
    Prepare {
        /// 模型 id
        model: String,
    },
    /// 激活（切换）模型
    Activate { model: String },
    /// 卸载模型释放内存
    Deactivate { model: Option<String> },
    /// 合成文本
    Say {
        #[arg(required = true)]
        text: Vec<String>,
        #[arg(long, default_value = "mock")]
        model: String,
        #[arg(long)]
        voice: Option<String>,
        #[arg(long, default_value_t = 1.0)]
        speed: f32,
        /// 复制产物到指定路径
        #[arg(short, long)]
        out: Option<PathBuf>,
    },
    /// 启动 HTTP 服务（Web UI / API）
    Serve {
        #[arg(long, default_value = "127.0.0.1")]
        host: String,
        #[arg(long, default_value_t = 8848)]
        port: u16,
        #[arg(long)]
        open: bool,
    },
    /// 打印运行时信息
    Info,
}

#[tokio::main]
async fn main() -> Result<()> {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env().unwrap_or_else(|_| "info".into()),
        )
        .with_target(false)
        .without_time()
        .init();

    let cli = Cli::parse();
    let core = Core::init_with(cli.data_dir.clone()).await?;

    if cli.verbose {
        spawn_log_printer(core.clone());
    }

    match cli.command {
        Command::List { refresh } => {
            let models = core.models(refresh).await;
            println!(
                "{:<18} {:<16} {:<10} {:<28} 状态",
                "ID", "名称", "引擎", "仓库"
            );
            for m in models {
                let state = if m.active {
                    "运行中(active)".to_string()
                } else {
                    m.runtime.state.clone()
                };
                println!(
                    "{:<18} {:<16} {:<10} {:<28} {}",
                    m.spec.id,
                    m.spec.name,
                    m.spec.engine,
                    if m.spec.repo.is_empty() {
                        "-"
                    } else {
                        &m.spec.repo
                    },
                    state
                );
            }
        }
        Command::Env { setup, model } => {
            let status = core.env_status().await;
            println!("{}", serde_json::to_string_pretty(&status)?);
            if setup {
                core.setup_env(model.as_deref()).await?;
                let status = core.env_status().await;
                println!("--- 安装后 ---");
                println!("{}", serde_json::to_string_pretty(&status)?);
            }
        }
        Command::Prepare { model } => {
            core.prepare(&model).await?;
            println!("✅ 模型 {model} 准备完成");
        }
        Command::Activate { model } => {
            let runtime = core.activate(&model).await?;
            println!("✅ 已激活 {model}: {}", serde_json::to_string(&runtime)?);
        }
        Command::Deactivate { model } => match model {
            Some(id) => {
                core.deactivate(&id).await?;
                println!("已释放 {id}");
            }
            None => {
                core.deactivate_all().await;
                println!("已释放全部模型");
            }
        },
        Command::Say {
            text,
            model,
            voice,
            speed,
            out,
        } => {
            let text = text.join(" ");
            let resp = core
                .synthesize(tts_core::SynthRequest {
                    model,
                    text,
                    voice,
                    speed,
                    extra: None,
                })
                .await?;
            let target = match out {
                Some(path) => {
                    std::fs::copy(&resp.audio_path, &path)
                        .with_context(|| format!("复制音频到 {} 失败", path.display()))?;
                    path
                }
                None => PathBuf::from(&resp.audio_path),
            };
            println!("{}", target.display());
            println!(
                "采样率 {} Hz / 时长 {} ms",
                resp.sample_rate, resp.duration_ms
            );
        }
        Command::Serve { host, port, open } => {
            let addr = format!("{host}:{port}").parse()?;
            let url = format!("http://{host}:{port}");
            println!("TTS Manager API: {url}");
            if open {
                let _ = open::that(&url);
            }
            tts_server::serve(core, addr).await?;
        }
        Command::Info => {
            println!("{}", serde_json::to_string_pretty(&core.info())?);
            let status = core.env_status().await;
            println!("{}", serde_json::to_string_pretty(&status)?);
        }
    }

    Ok(())
}

fn spawn_log_printer(core: Arc<Core>) {
    let mut rx = core.events.subscribe();
    tokio::spawn(async move {
        while let Ok(ev) = rx.recv().await {
            match ev {
                Event::Log {
                    source,
                    level,
                    message,
                    ..
                } => eprintln!("[{source}/{level}] {message}"),
                Event::Progress {
                    source,
                    stage,
                    percent,
                    message,
                    ..
                } => eprintln!(
                    "[{source}/{stage}] {}{}",
                    percent.map(|p| format!("{p:.0}% ")).unwrap_or_default(),
                    message
                ),
                Event::Status {
                    model,
                    state,
                    message,
                    ..
                } => eprintln!(
                    "[{model}] {state}{}",
                    message.map(|m| format!(": {m}")).unwrap_or_default()
                ),
                Event::Env { state, message, .. } => eprintln!("[env] {state}: {message}"),
            }
        }
    });
}
