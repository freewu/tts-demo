//! gpui 原生壳：左侧模型列表（可切换/准备），右侧日志。
//!
//! 后端跑在独立线程的 tokio runtime 上，通过 mpsc 与 UI 通信；
//! 同时在 127.0.0.1:8848 起 HTTP 服务，方便一键打开 React Web UI。

use std::sync::mpsc::{Receiver, Sender};
use std::time::Duration;

use anyhow::Result;
use gpui::{
    div, point, px, rgb, size, App, Application, Bounds, Context, IntoElement, MouseButton,
    ParentElement, Render, SharedString, Styled, Window, WindowBounds, WindowOptions,
};

use tts_core::{Core, EnvStatus, Event, ModelInfo};

const DEFAULT_ADDR: &str = "127.0.0.1:8848";

enum UiMsg {
    Models(Vec<ModelInfo>),
    Env(EnvStatus),
    Log(String),
    Url(String),
}

enum Action {
    Refresh,
    Activate(String),
    Deactivate(String),
    Prepare(String),
    OpenWeb,
}

struct TtsApp {
    actions: Sender<Action>,
    models: Vec<ModelInfo>,
    env: Option<EnvStatus>,
    logs: Vec<String>,
    url: Option<String>,
    busy: Option<String>,
}

impl TtsApp {
    fn new(cx: &mut Context<Self>) -> Self {
        let (actions, action_rx) = std::sync::mpsc::channel::<Action>();
        let (msg_tx, msg_rx) = std::sync::mpsc::channel::<UiMsg>();
        spawn_backend(action_rx, msg_tx);

        cx.spawn(async move |this, cx| loop {
            cx.background_executor().timer(Duration::from_millis(150)).await;
            let mut batch = Vec::new();
            while let Ok(msg) = msg_rx.try_recv() {
                batch.push(msg);
            }
            if batch.is_empty() {
                continue;
            }
            if this
                .update(cx, |this: &mut TtsApp, cx| {
                    for msg in batch {
                        this.apply(msg);
                    }
                    cx.notify();
                })
                .is_err()
            {
                break;
            }
        })
        .detach();

        Self {
            actions,
            models: Vec::new(),
            env: None,
            logs: Vec::new(),
            url: None,
            busy: None,
        }
    }

    fn apply(&mut self, msg: UiMsg) {
        match msg {
            UiMsg::Models(models) => self.models = models,
            UiMsg::Env(env) => self.env = Some(env),
            UiMsg::Url(url) => self.url = Some(url),
            UiMsg::Log(line) => {
                self.logs.push(line);
                if self.logs.len() > 400 {
                    self.logs.drain(0..100);
                }
            }
        }
    }

    fn send(&mut self, action: Action) {
        if let Action::Activate(id) = &action {
            self.busy = Some(format!("激活 {id}…"));
        }
        if let Action::Prepare(id) = &action {
            self.busy = Some(format!("准备 {id}…"));
        }
        let _ = self.actions.send(action);
    }
}

fn spawn_backend(actions: Receiver<Action>, msg: Sender<UiMsg>) {
    std::thread::Builder::new()
        .name("tts-backend".into())
        .spawn(move || {
            let rt = match tokio::runtime::Builder::new_multi_thread()
                .enable_all()
                .build()
            {
                Ok(rt) => rt,
                Err(err) => {
                    let _ = msg.send(UiMsg::Log(format!("创建 tokio runtime 失败: {err}")));
                    return;
                }
            };
            rt.block_on(async move {
                let core = match Core::init().await {
                    Ok(core) => core,
                    Err(err) => {
                        let _ = msg.send(UiMsg::Log(format!("初始化失败: {err}")));
                        return;
                    }
                };
                dispatch_status(&core, &msg).await;

                // 事件 -> UI 日志
                {
                    let mut rx = core.events.subscribe();
                    let log_tx = msg.clone();
                    tokio::spawn(async move {
                        while let Ok(ev) = rx.recv().await {
                            let _ = log_tx.send(UiMsg::Log(format_event(&ev)));
                        }
                    });
                }

                // HTTP 服务（React UI / 外部调用）
                match tts_server::spawn(core.clone(), DEFAULT_ADDR.parse().unwrap()).await {
                    Ok((addr, _handle)) => {
                        let _ = msg.send(UiMsg::Url(format!("http://{addr}")));
                    }
                    Err(err) => {
                        let _ = msg.send(UiMsg::Log(format!("HTTP 服务启动失败: {err}")));
                    }
                }

                loop {
                    tokio::time::sleep(Duration::from_millis(100)).await;
                    loop {
                        match actions.try_recv() {
                            Ok(Action::Refresh) => {}
                            Ok(Action::Activate(id)) => {
                                if let Err(err) = core.activate(&id).await {
                                    let _ = msg.send(UiMsg::Log(format!("激活失败: {err}")));
                                }
                            }
                            Ok(Action::Deactivate(id)) => {
                                let _ = core.deactivate(&id).await;
                            }
                            Ok(Action::Prepare(id)) => {
                                if let Err(err) = core.prepare(&id).await {
                                    let _ = msg.send(UiMsg::Log(format!("准备失败: {err}")));
                                }
                            }
                            Ok(Action::OpenWeb) => {
                                let url = format!("http://{DEFAULT_ADDR}");
                                let _ = open::that(&url);
                                let _ = msg.send(UiMsg::Log(format!("打开 Web UI: {url}")));
                            }
                            Err(std::sync::mpsc::TryRecvError::Empty) => break,
                            Err(std::sync::mpsc::TryRecvError::Disconnected) => return,
                        }
                        dispatch_status(&core, &msg).await;
                    }
                }
            });
        })
        .expect("启动后端线程失败");
}

async fn dispatch_status(core: &Core, msg: &Sender<UiMsg>) {
    let models = core.models(false).await;
    let env = core.env_status().await;
    let _ = msg.send(UiMsg::Models(models));
    let _ = msg.send(UiMsg::Env(env));
}

fn format_event(ev: &Event) -> String {
    match ev {
        Event::Log {
            source,
            level,
            message,
            ..
        } => format!("[{source}/{level}] {message}"),
        Event::Progress {
            source,
            stage,
            percent,
            message,
            ..
        } => format!(
            "[{source}/{stage}] {}{}",
            percent.map(|p| format!("{p:.0}% ")).unwrap_or_default(),
            message
        ),
        Event::Status {
            model,
            state,
            message,
            ..
        } => format!(
            "[{model}] {state}{}",
            message
                .as_ref()
                .map(|m| format!(": {m}"))
                .unwrap_or_default()
        ),
        Event::Env { state, message, .. } => format!("[env] {state}: {message}"),
    }
}

fn button(label: impl Into<SharedString>, tone: u32) -> impl IntoElement {
    div()
        .px(px(10.))
        .py(px(4.))
        .rounded(px(6.))
        .bg(rgb(tone))
        .text_color(rgb(0xf2f5ff))
        .text_sm()
        .hover(|s| s.opacity(0.85))
        .child(label.into())
}

impl Render for TtsApp {
    fn render(&mut self, _window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let env_badge = match &self.env {
            Some(env) if env.ready => format!("python 就绪 ({})", env.tool),
            Some(env) => format!("python 未就绪：{}", env.message),
            None => "检测 python 环境…".to_string(),
        };
        let env_color = match &self.env {
            Some(env) if env.ready => 0x1f8f5f,
            _ => 0x8a5a12,
        };

        let mut rows = Vec::new();
        for model in self.models.clone() {
            let id = model.spec.id.clone();
            let state = if model.active {
                "运行中".to_string()
            } else {
                model.runtime.state.clone()
            };
            let id_a = id.clone();
            let id_p = id.clone();
            let id_d = id.clone();
            let active = model.active;

            rows.push(
                div()
                    .flex()
                    .flex_row()
                    .items_center()
                    .justify_between()
                    .gap(px(12.))
                    .px(px(12.))
                    .py(px(8.))
                    .rounded(px(8.))
                    .bg(rgb(0x121a33))
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .gap(px(2.))
                            .child(div().text_sm().child(model.spec.name.clone()))
                            .child(
                                div()
                                    .text_xs()
                                    .text_color(rgb(0x8b97c6))
                                    .child(format!(
                                        "{} · {} · {}",
                                        model.spec.engine,
                                        if model.spec.repo.is_empty() {
                                            "本地"
                                        } else {
                                            &model.spec.repo
                                        },
                                        state
                                    )),
                            ),
                    )
                    .child(
                        div()
                            .flex()
                            .flex_row()
                            .gap(px(6.))
                            .child(
                                div()
                                    .id(SharedString::from(format!("prepare-{id_p}")))
                                    .on_mouse_down(MouseButton::Left, cx.listener(move |this, _, _, _| {
                                        this.send(Action::Prepare(id_p.clone()));
                                    }))
                                    .child(button("准备", 0x2b3a6b)),
                            )
                            .child(
                                div()
                                    .id(SharedString::from(format!("activate-{id_a}")))
                                    .on_mouse_down(MouseButton::Left, cx.listener(move |this, _, _, _| {
                                        this.send(Action::Activate(id_a.clone()));
                                    }))
                                    .child(button(if active { "使用中" } else { "切换" }, 0x1f6feb)),
                            )
                            .when(active, |el| {
                                el.child(
                                    div()
                                        .id(SharedString::from(format!("deactivate-{id_d}")))
                                        .on_mouse_down(MouseButton::Left, cx.listener(move |this, _, _, _| {
                                            this.send(Action::Deactivate(id_d.clone()));
                                        }))
                                        .child(button("卸载", 0x6b2b2b)),
                                )
                            }),
                    )
                    .into_any_element(),
            );
        }

        let log_lines: Vec<_> = self
            .logs
            .iter()
            .rev()
            .take(18)
            .rev()
            .map(|line| {
                div()
                    .text_xs()
                    .text_color(rgb(0x9aa7d4))
                    .child(line.clone())
                    .into_any_element()
            })
            .collect();

        div()
            .flex()
            .flex_col()
            .size_full()
            .bg(rgb(0x0b1020))
            .text_color(rgb(0xe6ebff))
            .p(px(16.))
            .gap(px(10.))
            .child(
                div()
                    .flex()
                    .flex_row()
                    .items_center()
                    .justify_between()
                    .child(div().text_lg().child("TTS Manager"))
                    .child(
                        div()
                            .flex()
                            .flex_row()
                            .gap(px(8.))
                            .items_center()
                            .child(
                                div()
                                    .px(px(8.))
                                    .py(px(3.))
                                    .rounded(px(6.))
                                    .bg(rgb(env_color))
                                    .text_xs()
                                    .child(env_badge),
                            )
                            .child(
                                div()
                                    .id("open-web")
                                    .on_mouse_down(MouseButton::Left, {
                                        let actions = self.actions.clone();
                                        move |_, _, _| {
                                            let _ = actions.send(Action::OpenWeb);
                                        }
                                    })
                                    .child(button("Web UI", 0x2b3a6b)),
                            ),
                    ),
            )
            .child(div().flex().flex_col().gap(px(6.)).children(rows))
            .child(
                div()
                    .flex()
                    .flex_col()
                    .flex_1()
                    .gap(px(2.))
                    .p(px(10.))
                    .rounded(px(8.))
                    .bg(rgb(0x0e1430))
                    .children(log_lines),
            )
            .child(
                div()
                    .text_xs()
                    .text_color(rgb(0x66739b))
                    .child(match (&self.url, &self.busy) {
                        (_, Some(busy)) => format!("{busy}"),
                        (Some(url), None) => format!("HTTP: {url}"),
                        (None, None) => "HTTP 服务未启动".to_string(),
                    }),
            )
    }
}

pub fn run() -> Result<()> {
    Application::new().run(|cx: &mut App| {
        let bounds = Bounds::new(point(px(80.), px(80.)), size(px(880.), px(640.)));
        let options = WindowOptions {
            window_bounds: Some(WindowBounds::Windowed(bounds)),
            ..Default::default()
        };
        cx.open_window(options, |_window, cx| cx.new(|cx| TtsApp::new(cx)))
            .expect("打开窗口失败");
        cx.activate(true);
    });
    Ok(())
}
