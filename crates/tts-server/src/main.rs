//! TTS Manager HTTP 服务入口。

use std::sync::Arc;

use anyhow::Result;
use clap::Parser;
use tracing_subscriber::EnvFilter;

use tts_core::assets;
use tts_core::Core;

#[derive(Parser, Debug)]
#[command(name = "tts-server", version, about = "TTS Manager API 服务")]
pub struct Args {
    /// 监听地址
    #[arg(long, default_value = "127.0.0.1")]
    pub host: String,
    /// 监听端口
    #[arg(long, env = "TTS_PORT", default_value_t = 8848)]
    pub port: u16,
    /// 自定义数据目录（等价于 TTS_HOME）
    #[arg(long, env = "TTS_HOME")]
    pub data_dir: Option<std::path::PathBuf>,
    /// 启动后自动打开浏览器
    #[arg(long, default_value_t = false)]
    pub open: bool,
}

#[tokio::main]
async fn main() -> Result<()> {
    tracing_subscriber::fmt()
        .with_env_filter(
            EnvFilter::try_from_default_env().unwrap_or_else(|_| EnvFilter::new("info")),
        )
        .with_target(false)
        .init();

    let args = Args::parse();
    let core = Core::init_with(args.data_dir.clone()).await?;
    let addr = format!("{}:{}", args.host, args.port).parse()?;

    tracing::info!("数据目录: {}", core.paths.root.display());
    tracing::info!("Python 源码: {}", core.env.python_dir().display());
    match assets::resolve_web_dir(&core.paths) {
        Some(dir) => tracing::info!("前端目录: {}", dir.display()),
        None => tracing::warn!("未找到 web/dist，先返回内置占位页（可运行 `just web-build`）"),
    }

    let url = format!("http://{}:{}", args.host, args.port);
    if args.open {
        let _ = open::that(&url);
    }
    tts_server::serve(Arc::clone(&core), addr).await
}
