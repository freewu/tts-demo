//! HTTP API。

use std::convert::Infallible;
use std::sync::Arc;

use axum::extract::{Path, Query, State};
use axum::http::{header, HeaderValue, StatusCode};
use axum::response::sse::{Event as SseEvent, KeepAlive, Sse};
use axum::response::{IntoResponse, Response};
use axum::routing::{delete, get, post};
use axum::{Json, Router};
use futures::StreamExt;
use serde::Deserialize;
use serde_json::{json, Value};
use tower_http::cors::CorsLayer;
use tower_http::services::{ServeDir, ServeFile};
use tower_http::trace::TraceLayer;

use tts_core::assets;
use tts_core::{Core, Event, SynthRequest};

pub struct AppState {
    pub core: Arc<Core>,
}

impl AppState {
    fn new(core: Arc<Core>) -> Self {
        Self { core }
    }
}

// ---------------------------------------------------------------- 错误

pub struct ApiError {
    status: StatusCode,
    message: String,
}

impl ApiError {
    fn bad_request(msg: impl Into<String>) -> Self {
        Self {
            status: StatusCode::BAD_REQUEST,
            message: msg.into(),
        }
    }

    fn internal(msg: impl Into<String>) -> Self {
        Self {
            status: StatusCode::INTERNAL_SERVER_ERROR,
            message: msg.into(),
        }
    }
}

impl From<anyhow::Error> for ApiError {
    fn from(err: anyhow::Error) -> Self {
        // 模型没准备好（权重没下完 / 依赖没装）是「状态冲突」，不是服务器错误
        if let Some(not_ready) = err.downcast_ref::<tts_core::core::NotReady>() {
            return Self {
                status: StatusCode::CONFLICT,
                message: not_ready.message.clone(),
            };
        }
        Self::internal(err.to_string())
    }
}

impl IntoResponse for ApiError {
    fn into_response(self) -> Response {
        (
            self.status,
            Json(json!({ "error": self.message, "ok": false })),
        )
            .into_response()
    }
}

// ---------------------------------------------------------------- 路由

pub fn router(core: Arc<Core>) -> Router {
    let app_core = core.clone();
    let state = Arc::new(AppState::new(core.clone()));
    let web_dir = assets::resolve_web_dir(&core.paths);

    let api = Router::new()
        .route("/health", get(health))
        .route("/info", get(info))
        .route("/models", get(list_models))
        .route("/settings", get(get_settings).put(put_settings))
        .route("/history", get(list_history))
        .route("/history/{file}", delete(delete_history))
        .route("/models/{id}", get(get_model))
        .route("/models/{id}/prepare", post(prepare_model))
        .route("/models/{id}/activate", post(activate_model))
        .route("/models/{id}/deactivate", post(deactivate_model))
        .route("/deactivate-all", post(deactivate_all))
        .route("/synthesize", post(synthesize))
        .route("/env", get(env_status))
        .route("/env/setup", post(env_setup))
        .route("/python", get(python_report))
        .route("/python/versions", get(python_versions))
        .route("/python/install", post(python_install))
        .route("/python/remove", post(python_remove))
        .route("/python/select", post(python_select))
        .route("/python/recreate", post(python_recreate))
        .route("/events", get(events_sse))
        .route("/logs", get(logs))
        .route("/hub/{*repo}", get(hub_probe));

    let mut router = Router::new()
        .nest("/api", api)
        .route("/audio/{file}", get(serve_audio))
        .layer(CorsLayer::permissive())
        .layer(TraceLayer::new_for_http())
        .with_state(state);

    let fallback_core = app_core.clone();
    router = match web_dir {
        Some(dir) => {
            // SPA 回退：静态文件命中则直接返回，否则交回 index.html 让前端路由接管。
            // 注意不能使用 `not_found_service`（它会把回退响应强制改成 404）。
            let index = dir.join("index.html");
            router.fallback_service(ServeDir::new(dir).fallback(ServeFile::new(index)))
        }
        None => router.fallback(move || {
            let core = fallback_core.clone();
            async move { fallback_page(&core).await }
        }),
    };

    router
}

// ---------------------------------------------------------------- 处理器

async fn health() -> Json<Value> {
    Json(json!({"ok": true, "service": "tts-server", "version": env!("CARGO_PKG_VERSION")}))
}

async fn info(State(app): State<Arc<AppState>>) -> Json<Value> {
    Json(app.core.info())
}

#[derive(Debug, Deserialize)]
struct ListQuery {
    #[serde(default)]
    refresh: bool,
}

async fn list_models(
    State(app): State<Arc<AppState>>,
    Query(q): Query<ListQuery>,
) -> Result<Json<Value>, ApiError> {
    let models = app.core.models(q.refresh).await;
    let env = app.core.env_status().await;
    Ok(Json(json!({
        "models": models,
        "env": env,
        // 兼容旧调用方：第一个启用的模型
        "active": app.core.active_model(),
        // 全部启用的模型（合成页在这几个之间切换）
        "active_models": app.core.active_models(),
    })))
}

// ---------------------------------------------------------------- 目录设置

async fn get_settings(State(app): State<Arc<AppState>>) -> Result<Json<Value>, ApiError> {
    let layout = app.core.layout();
    Ok(Json(json!({
        "layout": layout,
        "models_dir": app.core.paths.models_dir(),
        "out_dir": app.core.paths.out_dir(),
        "defaults": {
            "models_dir": app.core.paths.default_models_dir(),
            "out_dir": app.core.paths.default_out_dir(),
        },
        "root": app.core.paths.root,
    })))
}

#[derive(Debug, Deserialize)]
struct SettingsBody {
    /// 不传 = 不改；空字符串 = 恢复默认；绝对路径 = 改成它
    #[serde(default)]
    models_dir: Option<String>,
    #[serde(default)]
    out_dir: Option<String>,
}

async fn put_settings(
    State(app): State<Arc<AppState>>,
    Json(body): Json<SettingsBody>,
) -> Result<Json<Value>, ApiError> {
    // None（没传）保持原样，""（空串）恢复默认 —— 判断都在 core 里
    app.core.update_layout(body.models_dir, body.out_dir)?;
    get_settings(State(app)).await
}

// ---------------------------------------------------------------- 生成记录

#[derive(Debug, Deserialize)]
struct HistoryQuery {
    #[serde(default)]
    limit: Option<usize>,
}

async fn list_history(
    State(app): State<Arc<AppState>>,
    Query(q): Query<HistoryQuery>,
) -> Result<Json<Value>, ApiError> {
    let items = app.core.history(q.limit.unwrap_or(200));
    Ok(Json(json!({
        "items": items,
        "out_dir": app.core.paths.out_dir(),
    })))
}

async fn delete_history(
    State(app): State<Arc<AppState>>,
    Path(file): Path<String>,
) -> Result<Json<Value>, ApiError> {
    app.core.delete_history(&file)?;
    Ok(Json(json!({ "ok": true })))
}

async fn get_model(
    State(app): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Result<Json<Value>, ApiError> {
    let info = app.core.model(&id).await?;
    Ok(Json(json!(info)))
}

async fn prepare_model(
    State(app): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Result<Json<Value>, ApiError> {
    app.core.spec(&id)?;
    let core = app.core.clone();
    let model_id = id.clone();
    tokio::spawn(async move {
        if let Err(err) = core.prepare(&model_id).await {
            tracing::warn!("准备模型 {model_id} 失败: {err}");
        }
    });
    Ok(Json(
        json!({"ok": true, "status": "preparing", "model": id}),
    ))
}

async fn activate_model(
    State(app): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Result<Json<Value>, ApiError> {
    let core = app.core.clone();
    let model_id = id.clone();
    let handle = tokio::spawn(async move { core.activate(&model_id).await });
    let runtime = handle
        .await
        .map_err(|e| ApiError::internal(format!("任务异常: {e}")))??;
    Ok(Json(json!({"ok": true, "model": id, "runtime": runtime})))
}

async fn deactivate_model(
    State(app): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Result<Json<Value>, ApiError> {
    app.core.deactivate(&id).await?;
    Ok(Json(json!({"ok": true, "model": id})))
}

async fn deactivate_all(State(app): State<Arc<AppState>>) -> Json<Value> {
    app.core.deactivate_all().await;
    Json(json!({"ok": true}))
}

async fn synthesize(
    State(app): State<Arc<AppState>>,
    Json(req): Json<SynthRequest>,
) -> Result<Json<Value>, ApiError> {
    if req.text.trim().is_empty() {
        return Err(ApiError::bad_request("文本不能为空"));
    }
    let resp = app.core.synthesize(req).await?;
    Ok(Json(json!(resp)))
}

async fn env_status(State(app): State<Arc<AppState>>) -> Json<Value> {
    let status = app.core.env_status().await;
    Json(json!({
        "env": status,
        "paths": app.core.paths.describe().into_iter().map(|(k, v)| (k.to_string(), v)).collect::<std::collections::HashMap<_, _>>(),
        "uv": tts_core::env::PythonEnv::detect_uv().await,
    }))
}

#[derive(Debug, Default, Deserialize)]
struct SetupReq {
    model: Option<String>,
    /// 同时准备该模型的权重
    #[serde(default)]
    prepare: bool,
}

// ---------------------------------------------------------------- python 管理

#[derive(Debug, Default, Deserialize)]
struct RefreshQuery {
    #[serde(default)]
    refresh: bool,
}

async fn python_report(
    State(app): State<Arc<AppState>>,
    Query(q): Query<RefreshQuery>,
) -> Result<Json<Value>, ApiError> {
    let report = app.core.python_report(q.refresh).await;
    let env = app.core.env_status().await;
    Ok(Json(json!({ "report": report, "env": env })))
}

async fn python_versions(State(app): State<Arc<AppState>>) -> Json<Value> {
    match app.core.python_available_versions().await {
        Ok(versions) => Json(json!({ "ok": true, "versions": versions })),
        Err(err) => Json(json!({ "ok": false, "versions": [], "error": err.to_string() })),
    }
}

#[derive(Debug, Deserialize)]
struct VersionReq {
    version: String,
}

async fn python_install(
    State(app): State<Arc<AppState>>,
    Json(req): Json<VersionReq>,
) -> Result<Json<Value>, ApiError> {
    let core = app.core.clone();
    let version = req.version.clone();
    tokio::spawn(async move {
        match core.python_install(&version).await {
            Ok(installed) => core
                .events
                .info("python", format!("python {installed} 安装完成")),
            Err(err) => core
                .events
                .error("python", format!("安装 python {version} 失败: {err}")),
        }
    });
    Ok(Json(
        json!({ "ok": true, "started": true, "version": req.version }),
    ))
}

async fn python_remove(
    State(app): State<Arc<AppState>>,
    Json(req): Json<VersionReq>,
) -> Result<Json<Value>, ApiError> {
    app.core.python_remove(&req.version)?;
    Ok(Json(json!({ "ok": true })))
}

#[derive(Debug, Default, Deserialize)]
struct SelectReq {
    /// 空 / 缺省表示回到系统自动探测
    #[serde(default)]
    path: Option<String>,
}

async fn python_select(
    State(app): State<Arc<AppState>>,
    body: Option<Json<SelectReq>>,
) -> Result<Json<Value>, ApiError> {
    let req = body.map(|Json(b)| b).unwrap_or_default();
    app.core.python_select(req.path.as_deref())?;
    let env = app.core.env_status().await;
    Ok(Json(json!({ "ok": true, "env": env })))
}

#[derive(Debug, Default, Deserialize)]
struct RecreateReq {
    /// 为空则重装全部 extras
    #[serde(default)]
    model: Option<String>,
}

async fn python_recreate(
    State(app): State<Arc<AppState>>,
    body: Option<Json<RecreateReq>>,
) -> Result<Json<Value>, ApiError> {
    let req = body.map(|Json(b)| b).unwrap_or_default();
    let core = app.core.clone();
    let extras = match req.model.as_deref() {
        Some(id) => core.spec(id)?.extras().to_vec(),
        None => Vec::new(),
    };
    tokio::spawn(async move {
        if let Err(err) = core.python_recreate(&extras).await {
            core.events
                .error("python", format!("重建虚拟环境失败: {err}"));
        }
    });
    Ok(Json(json!({ "ok": true, "started": true })))
}

async fn env_setup(
    State(app): State<Arc<AppState>>,
    body: Option<Json<SetupReq>>,
) -> Result<Json<Value>, ApiError> {
    let req = body.map(|Json(b)| b).unwrap_or_default();
    let core = app.core.clone();
    let model = req.model.clone();
    let prepare = req.prepare;
    tokio::spawn(async move {
        if let Err(err) = core.setup_env(model.as_deref()).await {
            tracing::warn!("安装 python 环境失败: {err}");
        }
        if prepare {
            if let Some(model) = model {
                if let Err(err) = core.prepare(&model).await {
                    tracing::warn!("准备模型 {model} 失败: {err}");
                }
            }
        }
    });
    Ok(Json(json!({"ok": true, "status": "installing"})))
}

async fn logs(State(app): State<Arc<AppState>>, Query(q): Query<LogQuery>) -> Json<Value> {
    let limit = q.limit.unwrap_or(200).min(1000);
    let events: Vec<Event> = app.core.events.recent(limit);
    Json(json!({"events": events}))
}

#[derive(Debug, Deserialize)]
struct LogQuery {
    limit: Option<usize>,
}

async fn events_sse(
    State(app): State<Arc<AppState>>,
) -> Sse<impl futures::Stream<Item = Result<SseEvent, Infallible>>> {
    let rx = app.core.events.subscribe();
    let backlog: Vec<Result<SseEvent, Infallible>> = app
        .core
        .events
        .recent(50)
        .into_iter()
        .filter_map(|ev| serde_json::to_string(&ev).ok())
        .map(|data| Ok(SseEvent::default().event("event").data(data)))
        .collect();

    let live = futures::stream::unfold(rx, |mut rx| async move {
        loop {
            match rx.recv().await {
                Ok(ev) => {
                    let data = match serde_json::to_string(&ev) {
                        Ok(d) => d,
                        Err(_) => continue,
                    };
                    return Some((
                        Ok::<_, Infallible>(SseEvent::default().event("event").data(data)),
                        rx,
                    ));
                }
                Err(tokio::sync::broadcast::error::RecvError::Lagged(_)) => continue,
                Err(_) => return None,
            }
        }
    });

    let stream = futures::stream::iter(backlog).chain(live);
    Sse::new(stream).keep_alive(KeepAlive::default())
}

async fn hub_probe(
    State(app): State<Arc<AppState>>,
    Path(repo): Path<String>,
    Query(q): Query<ListQuery>,
) -> Json<Value> {
    let info = app.core.hub_info(&repo, q.refresh).await;
    Json(json!({"repo": repo, "info": info}))
}

async fn serve_audio(
    State(app): State<Arc<AppState>>,
    Path(file): Path<String>,
) -> Result<Response, ApiError> {
    if file.contains('/') || file.contains('\\') || file.contains("..") {
        return Err(ApiError::bad_request("非法文件名"));
    }
    let path = app.core.paths.out_dir().join(&file);
    if !path.exists() {
        return Err(ApiError {
            status: StatusCode::NOT_FOUND,
            message: format!("音频不存在: {file}"),
        });
    }
    let bytes = tokio::fs::read(&path)
        .await
        .map_err(|e| ApiError::internal(format!("读取音频失败: {e}")))?;
    let mime = match path
        .extension()
        .and_then(|e| e.to_str())
        .unwrap_or("wav")
        .to_ascii_lowercase()
        .as_str()
    {
        "mp3" => "audio/mpeg",
        "ogg" => "audio/ogg",
        "flac" => "audio/flac",
        _ => "audio/wav",
    };
    let mut resp = bytes.into_response();
    resp.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static(mime_header(mime)),
    );
    resp.headers_mut().insert(
        header::CACHE_CONTROL,
        HeaderValue::from_static("public, max-age=3600"),
    );
    Ok(resp)
}

fn mime_header(mime: &str) -> &'static str {
    match mime {
        "audio/mpeg" => "audio/mpeg",
        "audio/ogg" => "audio/ogg",
        "audio/flac" => "audio/flac",
        _ => "audio/wav",
    }
}

async fn fallback_page(core: &Arc<Core>) -> Response {
    let models = core.models(false).await;
    let env = core.env_status().await;
    let rows: String = models
        .iter()
        .map(|m| {
            format!(
                "<tr><td>{}</td><td>{}</td><td>{}</td><td>{}</td></tr>",
                html_escape(&m.spec.name),
                html_escape(&m.spec.engine),
                html_escape(&m.spec.repo),
                if m.active {
                    "激活中"
                } else {
                    &m.runtime.state
                }
            )
        })
        .collect();
    let body = format!(
        r#"<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">
<title>TTS Manager</title>
<style>
body{{font-family:ui-sans-serif,system-ui,"Segoe UI",sans-serif;background:#0b1020;color:#e6ebff;margin:0;padding:40px}}
h1{{font-size:22px;margin:0 0 8px}} .hint{{color:#8b97c6;font-size:13px;margin-bottom:24px}}
table{{border-collapse:collapse;width:100%;max-width:960px}} td,th{{padding:10px 12px;border-bottom:1px solid #1e2a52;text-align:left;font-size:14px}}
th{{color:#8b97c6;font-weight:500}} code{{background:#151c33;padding:2px 6px;border-radius:4px}}
.box{{background:#121a33;border:1px solid #1e2a52;border-radius:10px;padding:16px;max-width:960px}}
</style></head><body>
<h1>TTS Manager API 已启动</h1>
<div class="hint">未检测到 React 前端构建产物（web/dist）。运行 <code>just web-build</code> 或 <code>just dev</code> 后用 Vite 端口访问。</div>
<div class="box"><table><tr><th>模型</th><th>引擎</th><th>仓库</th><th>状态</th></tr>{rows}</table></div>
<div class="box" style="margin-top:16px">
<p>Python 环境：<code>{env_msg}</code>（venv: <code>{venv}</code>）</p>
<p>API 示例：<code>POST /api/models/breeze-tts-2/prepare</code> · <code>POST /api/synthesize</code> · <code>GET /api/events</code></p>
</div></body></html>"#,
        env_msg = html_escape(&env.message),
        venv = html_escape(&env.venv_python.unwrap_or_else(|| "未创建".into())),
    );
    (StatusCode::OK, axum::response::Html(body)).into_response()
}

fn html_escape(s: &str) -> String {
    s.replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
        .replace('"', "&quot;")
}
