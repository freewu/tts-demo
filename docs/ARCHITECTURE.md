# 架构说明

## 进程模型

```
tts-server (Rust, axum)
├── Core 在内存中持有：Catalog / PythonEnv / EventBus / WorkerRegistry
├── 一个 worker 子进程 = 一个已激活的模型（同一时刻最多一个 active）
│   └── stdin/stdout = JSONL 协议，stderr = 日志
├── 前端（React）通过 HTTP + SSE 交互
└── NSGo 桌面壳（desktop/，Go）作为另一种客户端走同一套 API
```

切换模型的语义：`activate(B)` = 释放 A 的 worker → （需要时）ensure 依赖 → 起 B 的 worker → `{"cmd":"load"}`。

## 桌面壳（desktop/，NSGo + Go）

```
main.go      nsgo.Run(Root)；退出时 defer stopServer()
app.go       侧栏 + 四页路由（Dynamic 切页）；主题与窗口尺寸
client.go    /api/* 的 Go 类型（与 api.rs 一一对应）与极简 HTTP 客户端
store.go     store（纯数据）+ ui（信号）+ 动作：refresh / connect / prepare / synth / python*
backend.go   后端探测与进程管理：health → 找 tts-server → 拉起 → taskkill / Kill 收树
ui.go        视觉基线与复用件：card / chip / button / kv / input / notice
page_*.go    模型 / 合成 / Python 环境 / 日志四个页面
audio.go     试听：Windows Media.SoundPlayer、macOS afplay、Linux paplay/aplay/ffplay
*_test.go    nsgotest 无头 UI 测试；TTS_API_PROBE 可选跑真实后端契约
```

状态更新只有一条路径：网络 goroutine → `Scope.Post` → 改 `store` → `rev.Set(+1)`，
所有绑定（`ContentFunc` / `StyleFunc` / `Each` 的 items）都读 `rev`，因此不会出现并发写 UI。

## 关键模块（crates/tts-core）

| 文件 | 职责 |
| --- | --- |
| `paths.rs` | 运行时目录布局（`TTS_HOME`、venv、模型缓存、输出、日志） |
| `assets.rs` | `RustEmbed` 内嵌 `python/`，首次运行解包到 `$TTS_HOME/python` |
| `models.rs` | 解析 `models.toml`，多来源合并，`ModelSpec` / `Voice` |
| `env.rs` | venv 创建（uv 优先）、`pip install -e .[extras]`、模块探测、worker 启动命令与环境变量 |
| `hub.rs` | HF Hub 元数据探测（`/api/models/{repo}?blobs=true`），带超时与缓存 |
| `worker.rs` | 子进程生命周期、JSONL 收发、pending 请求表、日志转发 |
| `events.rs` | 广播事件总线 + 环形缓冲（SSE / CLI 共用） |
| `core.rs` | 门面：list / prepare / activate / deactivate / synthesize / info |

## worker 协议（JSONL）

请求：

```json
{"id":"1","cmd":"load"}
{"id":"2","cmd":"synthesize","text":"你好","voice":"formant","speed":1.0}
{"id":"3","cmd":"prefetch"}
{"id":"4","cmd":"voices"}
{"id":"5","cmd":"shutdown"}
```

响应与事件：

```json
{"id":"2","type":"result","ok":true,"audio_path":"...","sample_rate":24000,"duration_ms":1200,"meta":{...}}
{"id":"2","type":"error","ok":false,"message":"..."}
{"type":"log","level":"info","message":"加载完成"}
{"type":"progress","stage":"synth","percent":80,"message":"写入 wav"}
{"type":"ready","voices":["sine","formant"]}
```

`protocol.install_stdout_guard()` 把 `sys.stdout` 重定向到 stderr，保证第三方库打印不会污染协议通道。

## 引擎抽象（python/tts_worker/engines）

- `mock`：纯 Python 生成正弦/共振峰，零依赖，CI 与离线验证用。
- `edge`：`edge-tts`，在线合成，零权重。
- `hf-transformers`：`huggingface_hub` 下载快照 + `transformers` 加载，多策略探测推理接口。

新增引擎：继承 `Engine`，实现 `load()` / `synthesize()` / `voices()`，在 `engines/__init__.py` 的工厂里注册，然后在 `models.toml` 里把 `engine` 指向它。

## 前端

- `web/src/api.ts`：所有 HTTP 调用 + SSE 订阅。
- `App.tsx`：模型列表（准备/切换/卸载）、SSE 日志流、15s 兜底轮询、环境横幅。
- `ModelCard.tsx`：状态点、Hub 探测结果、动作按钮。
- `SynthPanel.tsx`：模型/音色/语速选择，合成结果用 `<audio>` 播放 `/audio/{file}`。
- `LogPanel.tsx`：实时日志，可隐藏 stderr / 暂停滚动。

开发态 Vite 把 `/api`、`/audio` 代理到 `http://127.0.0.1:8848`；生产态 `tts-server` 用 `ServeDir` 托管 `web/dist`，找不到文件时回退 `index.html`。

## 失败处理

- Hub 探测失败：只影响卡片信息，不阻塞列表；`refresh=false` 时只读缓存，网络探测一律走后端预热任务。
- Python 依赖缺失：`synthesize` 返回明确错误并提示「准备环境」，日志里能看到 pip 原文。
- worker 崩溃：请求方收到「worker 已退出」，状态置为 `error`，下次 `activate` 会重启进程。
