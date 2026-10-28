//! TTS Manager 桌面壳。
//!
//! 两种运行方式：
//! - 默认（不带 feature）：仅提示如何启用 gpui，避免 CI 被重型依赖拖垮；
//! - `--features gpui`：基于 gpui 的原生窗口，内嵌同一套 HTTP API + React UI 入口。

#[cfg(feature = "gpui")]
mod app;

use anyhow::Result;

fn main() -> Result<()> {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env()
                .unwrap_or_else(|_| "info".into()),
        )
        .with_target(false)
        .init();

    #[cfg(feature = "gpui")]
    {
        app::run()
    }

    #[cfg(not(feature = "gpui"))]
    {
        eprintln!("tts-desktop 未编译 gpui 界面（默认关闭以缩短构建时间）。");
        eprintln!("启用方式：");
        eprintln!("  just desktop");
        eprintln!("  cargo run -p tts-desktop --features gpui");
        eprintln!();
        eprintln!("只想用 Web UI：just dev（服务端 + Vite）");
        Ok(())
    }
}
