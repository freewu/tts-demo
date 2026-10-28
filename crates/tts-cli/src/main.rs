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
    /// 管理 python 解释器（系统 / 应用内置）
    Python {
        #[command(subcommand)]
        action: PythonAction,
    },
    /// 查看 / 修改权重目录与产物目录
    Settings {
        /// 新的权重目录
        #[arg(long)]
        models_dir: Option<String>,
        /// 新的产物目录
        #[arg(long)]
        out_dir: Option<String>,
        /// 恢复默认目录
        #[arg(long)]
        reset: bool,
    },
    /// 生成记录
    History {
        /// 只列前 N 条
        #[arg(long, default_value_t = 20)]
        limit: usize,
        /// 删除一条（写文件名）
        #[arg(long)]
        delete: Option<String>,
    },
    /// 打印运行时信息
    Info,
}

#[derive(Subcommand, Debug)]
enum PythonAction {
    /// 列出可用解释器与已托管版本
    List {
        #[arg(long)]
        refresh: bool,
    },
    /// 可下载的版本（来自 python-build-standalone）
    Versions,
    /// 下载并安装一个独立版本，例如 3.12
    Install { version: String },
    /// 删除应用托管的版本
    Remove { version: String },
    /// 选择基础解释器（--system 回到自动探测）
    Use {
        path: Option<String>,
        #[arg(long)]
        system: bool,
    },
    /// 用当前基础解释器重建 venv 并重装依赖
    Recreate {
        #[arg(long)]
        model: Option<String>,
    },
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
                "{:<18} {:<16} {:<10} {:<28} {:<12} 权重",
                "ID", "名称", "引擎", "仓库", "状态"
            );
            for m in models {
                let state = if m.active {
                    "运行中(active)".to_string()
                } else {
                    m.runtime.state.clone()
                };
                // 权重一列直接写进度，CLI 里也能看出下载到哪了
                let weights = weights_cell(&m.weights);
                println!(
                    "{:<18} {:<16} {:<10} {:<28} {:<12} {}",
                    m.spec.id,
                    m.spec.name,
                    m.spec.engine,
                    if m.spec.repo.is_empty() {
                        "-"
                    } else {
                        &m.spec.repo
                    },
                    state,
                    weights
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
        Command::Settings {
            models_dir,
            out_dir,
            reset,
        } => {
            let layout = if reset {
                core.update_layout(Some(String::new()), Some(String::new()))?
            } else if models_dir.is_some() || out_dir.is_some() {
                core.update_layout(models_dir, out_dir)?
            } else {
                core.layout()
            };
            println!("权重目录: {}", core.paths.models_dir().display());
            println!("产物目录: {}", core.paths.out_dir().display());
            if !layout_file_empty(&layout) {
                println!("（覆盖配置写在 {}）", core.paths.layout_file().display());
            }
            if reset {
                println!("✅ 已恢复默认目录");
            }
        }
        Command::History { limit, delete } => {
            if let Some(file) = delete {
                core.delete_history(&file)?;
                println!("✅ 已删除 {file}");
            } else {
                let items = core.history(limit);
                if items.is_empty() {
                    println!("还没有生成记录（合成成功后会写进这个目录）");
                }
                for item in items {
                    println!(
                        "{:<20} {:<14} {:>6.2}s  {}",
                        item.meta.model.clone().unwrap_or_else(|| "未知模型".into()),
                        item.meta.voice.clone().unwrap_or_else(|| "默认".into()),
                        item.meta.duration_ms.unwrap_or(0) as f64 / 1000.0,
                        item.file
                    );
                }
            }
        }
        Command::Python { action } => match action {
            PythonAction::List { refresh } => {
                let report = core.python_report(refresh).await;
                println!("{}", report.message);
                println!("平台: {} 可下载: {}", report.platform, report.can_download);
                println!(
                    "当前选择: {}",
                    report
                        .selected
                        .as_deref()
                        .unwrap_or("（自动探测系统 python）")
                );
                println!();
                println!("{:<3} {:<10} {:<8} {:<40} 路径", "", "版本", "来源", "说明");
                for it in &report.interpreters {
                    println!(
                        "{:<3} {:<10} {:<8} {:<40} {}",
                        if it.selected { "*" } else { " " },
                        it.version,
                        it.source,
                        it.label,
                        it.path
                    );
                }
                if !report.managed.is_empty() {
                    println!();
                    println!(
                        "应用内置版本（{}，共 {:.1} MB）:",
                        report.managed.len(),
                        report.managed_bytes as f64 / 1e6
                    );
                    for (ver, path) in &report.managed {
                        println!("  {ver:<10} {path}");
                    }
                }
            }
            PythonAction::Versions => {
                let versions = core.python_available_versions().await?;
                for v in versions {
                    println!("{v}");
                }
            }
            PythonAction::Install { version } => {
                let installed = core.python_install(&version).await?;
                println!("✅ python {installed} 已安装");
                println!("提示: 用 `tts python use <path>` 切过去，再 `tts python recreate`");
            }
            PythonAction::Remove { version } => {
                core.python_remove(&version)?;
                println!("✅ 已删除 python {version}");
            }
            PythonAction::Use { path, system } => {
                if system {
                    core.python_select(None)?;
                } else {
                    let path =
                        path.ok_or_else(|| anyhow::anyhow!("请提供解释器路径或 --system"))?;
                    core.python_select(Some(&path))?;
                }
                let status = core.env_status().await;
                if status.base_mismatch {
                    println!("⚠️ venv 仍由旧解释器创建，运行 `tts python recreate` 生效");
                }
            }
            PythonAction::Recreate { model } => {
                let extras = match model {
                    Some(id) => core.spec(&id)?.extras().to_vec(),
                    None => Vec::new(),
                };
                core.python_recreate(&extras).await?;
                println!("✅ 虚拟环境已重建");
            }
        },
        Command::Info => {
            println!("{}", serde_json::to_string_pretty(&core.info())?);
            let status = core.env_status().await;
            println!("{}", serde_json::to_string_pretty(&status)?);
        }
    }

    Ok(())
}

/// 「权重」这一列：就绪 / 无需权重 / 未下载 / 1.2 GiB / 2.8 GiB (42%)。
/// 有没有真正覆盖默认目录（用于提示配置文件在哪）。
fn layout_file_empty(layout: &tts_core::Layout) -> bool {
    layout.models_dir.is_none() && layout.out_dir.is_none()
}

fn weights_cell(w: &tts_core::core::WeightsStatus) -> String {
    let human = tts_core::core::human_bytes;
    match w.state.as_str() {
        "ready" if w.downloaded_bytes == 0 => "无需权重".to_string(),
        "ready" => format!("就绪 {}", human(w.downloaded_bytes)),
        "missing" if w.total_bytes == 0 => "未下载".to_string(),
        _ => {
            let mut text = human(w.downloaded_bytes);
            if w.total_bytes > 0 {
                text.push_str(&format!(" / {}", human(w.total_bytes)));
            }
            if let Some(percent) = w.percent {
                text.push_str(&format!(" ({percent:.0}%)"));
            }
            text
        }
    }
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
                    bytes,
                    ..
                } => {
                    let amount = bytes
                        .map(|b| match b.total {
                            0 => format!("{} ", tts_core::core::human_bytes(b.done)),
                            total => format!(
                                "{} / {} ",
                                tts_core::core::human_bytes(b.done),
                                tts_core::core::human_bytes(total)
                            ),
                        })
                        .unwrap_or_default();
                    eprintln!(
                        "[{source}/{stage}] {}{}{}",
                        amount,
                        percent.map(|p| format!("{p:.0}% ")).unwrap_or_default(),
                        message
                    );
                }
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
