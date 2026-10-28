//! TTS Manager HTTP 服务（库形态，供 CLI / 桌面壳复用）。

pub mod api;

use std::net::SocketAddr;
use std::sync::Arc;

use anyhow::Result;

use tts_core::Core;

/// 在指定地址上启动 API + 静态站点。
pub async fn serve(core: Arc<Core>, addr: SocketAddr) -> Result<()> {
    let listener = tokio::net::TcpListener::bind(addr).await?;
    tracing::info!("API 就绪: http://{addr}");
    axum::serve(listener, api::router(core)).await?;
    Ok(())
}

/// 后台启动服务，返回实际监听地址。
pub async fn spawn(
    core: Arc<Core>,
    addr: SocketAddr,
) -> Result<(SocketAddr, tokio::task::JoinHandle<()>)> {
    let listener = tokio::net::TcpListener::bind(addr).await?;
    let local = listener.local_addr()?;
    let router = api::router(core);
    let handle = tokio::spawn(async move {
        if let Err(err) = axum::serve(listener, router).await {
            tracing::error!("HTTP 服务退出: {err}");
        }
    });
    Ok((local, handle))
}
