# 架构说明

## 进程模型

```
tts-server (Go, net/http)
├── Core 在内存中持有：Catalog / PythonEnv / EventBus / WorkerRegistry / Hub 缓存
├── 一个 worker 子进程 = 一个已激活的模型（可以同时启用多个）
│   └── stdin/stdout = JSONL 协议，stderr = 日志
├── 前端（React）通过 HTTP + SSE 交互
└── NSGo 桌面壳（desktop/，Go）作为另一种客户端走同一套 API
```

启用模型的语义：`Activate(B)` = 权重就绪校验 → 依赖校验 → 起 B 的 worker → `{"cmd":"load"}`。
任何一步没准备好都返回 **409**（`core.NotReadyError`），激活路径不做下载。
已启用的模型互不排斥，「合成」页在下拉里挑一个。

## 代码分层

| 包 | 职责 |
| --- | --- |
| `internal/core` | 门面：`Models` / `Prepare` / `Activate` / `Deactivate` / `Synthesize` / `Info` / `ListVoices`·`SaveVoice`·`ImportVoice`·`DeleteVoice` / `EnvGroups`·`SetActiveEnvGroup`；权重状态与进度聚合 |
| `internal/api` | 路由（Go 1.22 `ServeMux` 的 `GET /api/models/{id}` 模式）、SSE、静态文件与 SPA 回退、错误码映射 |
| `internal/models` | 解析 `models.toml`，多来源合并，`ModelSpec` / `Voice`（含 `platforms` 过滤） |
| `internal/gpu` | CUDA 探测（venv `torch.cuda.is_available()` → `nvidia-smi` 兜底，90s 缓存），`requires_gpu` 的模型据此判定「本机不可用」 |
| `internal/paths` | 运行时目录布局（`TTS_HOME`、`venv`、`venvs/<组>`、模型缓存、产物、日志、参考音频库） |
| `internal/voices` | 克隆音色的参考音频库（`<root>/voices`）：内容寻址保存（`clone-<sha1前12位>`）、导入本机文件、挡目录穿越的 `Resolve`、wav 时长解析、32 MiB 上限 |
| `internal/pyenv` | venv 创建（uv 优先）、`pip install -e .[extras]`、模块探测、worker 启动命令与环境变量 |
| `internal/source` | 按版本拉官方源码 tarball（镜像 → 直连，解到 `.tmp` 再 rename，写 `.tts-source.json` 标记），手工 clone 的目录直接沿用 |
| `internal/pythons` | 应用内下载 / 托管的 CPython（python-build-standalone），解释器探测与选择 |
| `internal/worker` | 子进程生命周期、JSONL 收发、pending 请求表、日志转发 |
| `internal/hub` | HF Hub 元数据探测（`/api/models/{repo}?blobs=true`），官方站 → 镜像回退 |
| `internal/events` | 广播事件总线 + 环形缓冲（SSE / CLI / 日志文件共用） |
| `internal/history` | 生成记录：产物目录扫描 + sidecar JSON |
| `assets.go` | `//go:embed python` 内嵌 worker 源码，首次运行解包到 `$TTS_HOME/runtime/python` |
| `catalog.go` | `//go:embed config/models.toml`，内置默认清单 |
| `cmd/tts-server` | `tts-server --port 8848`，托管 API + `web/dist` |
| `cmd/tts` | `tts list / prepare / activate / say / serve ...`（CLI 与 HTTP 两种路径共用 core） |

前端静态站点查找顺序：`$TTS_HOME/runtime/web` → 可执行文件旁的 `web/dist` → 仓库内 `web/dist`
（`tts.ResolveWebDir`）；都没有时返回内置占位页（列出模型与环境状态，提示先 `just web-build`）。

## 桌面壳（desktop/，NSGo + Go）

```
main.go      nsgo.Run(Root)；退出时 defer stopServer()
app.go       侧栏 + 六页路由（Dynamic 切页）；主题与窗口尺寸
client.go    /api/* 的 Go 类型（与 internal/api/api.go 一一对应）与极简 HTTP 客户端
store.go     store（纯数据）+ ui（信号）+ 动作：refresh / connect / prepare / synth / python*
backend.go   后端探测与进程管理：health → 找 bin/tts-server → 拉起 → taskkill / Kill 收树
ui.go        视觉基线与复用件：card / chip / button / kv / input / notice
page_*.go    合成 / 模型 / 生成记录 / Python 环境 / 日志 / 设置 六个页面
audio.go     试听：Windows MCI(winmm)、macOS afplay、Linux paplay/aplay/ffplay
*_test.go    nsgotest 无头 UI 测试；TTS_API_PROBE 可选跑真实后端契约
```

状态更新只有一条路径：网络 goroutine → `Scope.Post` → 改 `store` → `rev.Set(+1)`，
所有绑定（`ContentFunc` / `StyleFunc` / `Each` 的 items）都读 `rev`，因此不会出现并发写 UI。

克隆音色的条形列表用 `core.Each`（`page_synth.go` 的 `cloneChips`），而不是把列表算完拼成静态节点：
导入/删除之后库会变，`Each` 才按 key 增量更新，否则一进页面就把当时的库「冻」在界面上。

## worker 协议（JSONL）

请求：

```json
{"id":"1","cmd":"load"}
{"id":"2","cmd":"synthesize","text":"你好","voice":"formant","speed":1.0,"extra":{"ref_audio":"D:/voices/clone-0123456789ab.wav","ref_text":"参考音频的文字稿"}}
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
{"type":"progress","stage":"download","percent":42,"message":"1.2 GiB / 2.8 GiB","bytes":1288490188,"total_bytes":3006477107,"files_done":3,"files_total":7,"file":"model-00001-of-00002.safetensors","file_bytes":536870912,"file_total_bytes":1073741824}
{"type":"ready","voices":["sine","formant"]}
```

`internal/worker.ParseProgressBytes` 只透传字段，不做聚合；聚合在 `core.WeightsStatus`。

## 权重状态（下载进度 + 激活门槛）

```
磁盘扫描 ($HF 缓存 blobs/snapshots)  ─┐
worker 实时进度 (progress:download)  ─┼→ WeightsStatus ─→ /api/models[].weights ─→ UI 进度条
完成标记 ready.json                  ─┘        │
                                              └→ 判定能不能激活（409）
```

- `EventBus` 的环形缓冲对同一 `(source, stage)` 的 `progress` 事件只保留最新一条，
  防止高频下载进度把真日志挤掉；SSE 订阅者仍然逐条收到。
- 同一条事件还会通过 `EventBus.SetSink` 落到 `$TTS_HOME/logs/yyyy-mm-dd.log`（`events.FileSink`）：
  按事件自己的时间戳分天、一行一次 append 不缓冲，退出/被 kill 也不丢已写的行；
  重复的进度行（同阶段同内容）不写第二遍。
- `core.InitWith` 起一个订阅 goroutine，把 `progress` 写进 `runtime.progress`（内存），
  `status` 进入 `ready` / `error` / `idle` 时清空，UI 不会卡在「下载中」。
- 完成标记 `$TTS_HOME/models/state/<id>/ready.json` 记录 `repo` / `bytes` / `files` / 时间；
  缓存目录被删掉时标记自动失效（避免用旧标记骗过激活）。
- `prepare` 用 `map[string]bool` + 互斥锁去重，重复点击不会起两份下载；
  `snapshot()` 先做一次 `local_files_only=True`，已下完就直接返回，不再闪一次 0%。

`protocol.install_stdout_guard()` 把 `sys.stdout` 重定向到 stderr，保证第三方库打印不会污染协议通道。

## 错误码约定

| 情况 | HTTP | 类型 |
| --- | --- | --- |
| 权重没下完 / 依赖没装 → 启用 | 409 | `core.NotReadyError` |
| id 不在清单里 | 404 | `core.UnknownModelError` |
| 请求体非法 / 相对目录 / 非法文件名 / 给不能克隆的模型传 `ref_audio` | 400 | `api.badRequest`、`core.ErrInvalidInput`、`voices.ErrBadInput` |
| 参考音频在库里找不到 | 404 | `voices.ErrNotFound`（`errors.Is` 判定） |
| 合成任务 id 不存在 / 已被清掉 | 404 | `core.ErrJobNotFound` |
| 其他 | 500 | 其余 error |

## 异步合成（`core/jobs.go`）

`POST /api/synthesize` 只做两件事：参数校验 + 排队，然后立刻回 **202** + `{job:{id,state}}`。
真正的推理在后台 goroutine 里跑，客户端拿着 id 轮询 `GET /api/synthesize/{id}`。

```
客户端            API                     core
  │ POST /synthesize │                      │
  │─────────────────▶│ validateSynth ───────▶│ 参数错立刻 400/404（不排队）
  │◀── 202 {job{id}} │ EnqueueSynth ────────▶│ jobs.add → go func(){ Synthesize() }
  │                  │                      │
  │ GET /synthesize/{id}（每秒一次）        │
  │─────────────────▶│ SynthJob(id) ────────▶│ state: queued → running → done/failed
  │◀── {job{state}}  │                      │ done 时带 result（audio_url / duration_ms）
```

为什么不能同步：长文本推理十几分钟很正常，浏览器 `fetch`、反向代理、桌面壳的
`http.Client`（30 秒 `Timeout`）谁先到超时就掐连接 —— 用户看到「合成失败」，
其实模型还在跑，结果白扔。现在每个 HTTP 请求都是毫秒级，跑两小时也不会超时。

| 细节 | 实现 |
| --- | --- |
| 任务存档 | 内存里只留最近 20 条（`jobKeepLast`）；长跑结果本身落在 `history`（sidecar）里 |
| 重启后 | 任务表是内存的，重启即空 → 客户端拿到 404「任务不存在（可能已经过期）」 |
| 参数校验 | `EnqueueSynth` 里先 `validateSynth`，所以「未知模型 / 空文本 / 不能克隆却给 ref_audio」还是即时 4xx |
| 测试 | `c.SetSynthRunner(fn)` 换掉执行体，不然排个队就要起 python、加载几 GB 权重 |
| 客户端 | web `api.synthJob()` 轮询；桌面壳 `u.action` 里同一个循环，耗时挂在 `busySince` 上现算 |

## 克隆音色（参考音频）

```
web: <input type=file>            ┐  multipart 字段 file
desktop: 粘贴绝对路径 + 导入      ┴→ POST /api/voices ─→ core.SaveVoice / ImportVoice
desktop: ● 录制声音（MCI 录音）   ┘                       └→ voices.Store（内容寻址 clone-<sha1前12位>.<ext>）
试听：GET /api/voices/{id}/audio ─→ voices.Resolve → http.ServeFile（带 Range）
合成：{ref_audio: "<库里的文件名>", ref_text?: "..."}
      └→ core.synthExtra（`clone = true` 才放行）→ voices.Resolve 换成绝对路径
         └→ worker synthesize 的 `extra.ref_audio` / `extra.ref_text`
            └→ Engine.reference(extra) → 各引擎各自用掉
```

- 录音和试听都在桌面壳里用 Windows 的 MCI（`winmm`）：录音固定 24kHz/16bit/单声道
  （`open new type waveaudio` + `set ...` + `record` + `save`），录完的临时 wav 走和
  「导入路径」同一条 `POST /api/voices` 入库，入库后删掉临时文件；试听和合成产物共用
  一个 MCI 别名，所以先 `close` 再 `open`（按钮的 ▶/■ 由 `audio.go` 里记的路径驱动）。
  测试用 `TTS_NO_RECORD=1` 换成假录音（写一段 1 秒静音 wav），不然跑测试会真占麦克风。
- 参考文本在桌面壳里按取样 id 各记一份（`store.refTexts`）：切取样不串文本——
  文本配错音色，克隆出来的就不是那个人的声音了。
- 清单里 `clone = true` 才露出上传区 / 才接受 `ref_audio`；参数校验放在 `core.Synthesize`
  的**激活之前**——不能克隆的模型不该为了报错去下 10 GB 权重。
- `Engine.reference()`（`base.py`）是唯一的解析入口：没给路径 → `(None, ref_text)`；
  给了但文件不在 → `EngineError`（多半是用户删了库里的文件）。
- 各引擎用法：`coqui` → `speaker_wav`；`chattts` → `sample_audio_speaker()`（拿到 `spk_smp`
  prompt 编码，必须配 `InferCodeParams(spk_smp=..., txt_smp=...)`；塞进 `spk_emb` 会
  `lzma.LZMAError: Corrupt input data`——两套编码格式完全不同）；
  `qwen-tts` → `generate_voice_clone`；`breeze` → request 的 `ref_audio_path`+`ref_text`（必须成对）。

## 环境组（共享环境 / 专用 venv）

依赖钉得互相打架的模型（IndexTTS 2 要 `python < 3.12` + `torch==2.8.*` + `transformers==4.52.1`，
`breeze` 要 `torch==2.9.1` + `transformers==4.57.3`）不可能共用一个 venv，所以按「组」隔离：

| 概念 | 实现 |
| --- | --- |
| 组的定义 | `ModelSpec.Venv`（空 = 共享环境），组名就是目录名；组展示名取该组第一个模型的 `Name` + 「专用环境」 |
| 共享环境 | `$TTS_HOME/venv`，`pyenv.Env` 老路径，一切照旧 |
| 专用环境 | `$TTS_HOME/venvs/<组名>`，基础解释器按 `ModelSpec.Python` 挑（`3.11` → 有就用，没有就报 `Problem`），并各自记 `.tts-base.txt` |
| 激活 | `$TTS_HOME/config/env.toml` 的 `active = "<组名>"`；`Core.SetActiveEnvGroup` 先 `DeactivateAll()`，再换指针，需要时 `ensureGroupVenv` |
| 互斥 | `Core.blockedByVenv(spec)` 在 `checkUsable` / `Models` 的 `Usable`+`BlockedReason` / `SetupEnv` 三处统一拦，文案说清「当前激活的是哪个组、去哪切」 |
| 切换 | `POST /api/env/activate {"venv": ""}`（空串回共享环境）；`GET /api/env` 与 `GET /api/python` 都带 `groups` |

要点：

- 两边的 venv 都留在磁盘上，切回来**不重装**；切换失败（比如本机没 python 3.11）也算切成功了，
  只把问题挂在 `EnvGroup.Problem` 上一直提示；
- `ensureGroupVenv` 失败只 `Warn`；不为了一个环境把整个切换回滚；
- 未激活的组用 `pyenv.TerseStatus`（只看 venv python 在不在，不启 python 进程），
  `Models` 里按组缓存状态各算一次；
- `Core.GPU(false)` 在 `Models` 里提到循环外只探一次（原来每个模型一次，9 个模型 ~1s）；
- 持 `envMu` 时不能调 `envFor`（它会再拿锁 → 死锁），`SetActiveEnvGroup` 里内联创建句柄；
- IndexTTS 的依赖靠官方仓库自己的 `pyproject.toml`：`pyenv.Install(bus, extras, sources...)`
  会对每组源码目录再跑一次 `pip install -e <dir>`，我们的 extras 里**不**声明它的 torch。

## 启用的模型（`$TTS_HOME/config/state.toml`）

「启用」是用户意图，不是磁盘事实（权重下完没下完由 `models/state/<id>/ready.json` 管），
所以单独落在 `config/state.toml` 的 `enabled = [...]`：

| 操作 | 对 `c.active` | 对 worker | 落盘 |
| --- | --- | --- | --- |
| `Core.Activate` | 加入（去重） | 拉起并 `Load()` | `persistEnabled()` |
| `Core.Deactivate` | 移出 | `Shutdown()` | `persistEnabled()` |
| `Core.DeactivateAll` | **不动**（切环境组 / 重建 venv 用） | 全部 `Shutdown()` | 不动 |
| `Core.DisableAll` | 清空（`POST /api/deactivate-all`） | 全部 `Shutdown()` | `persistEnabled()` |

要点：

- `InitWith` 里 `loadEnabled()` 只恢复列表、**不拉 worker**（模型动辄几 GB，启动时不该吃内存/显存）；
  合成路径本来就有兜底（`Synthesize` 发现 worker 没就绪就先 `Activate`），所以第一次合成时再加载；
- 恢复时把 runtime 置成 `idle` + 「已启用（第一次合成时会自动加载）」；清单里已经没有的 id 直接丢掉，
  坏文件按「没记录」处理（这只是个便利功能，不能因为它挡住启动）；
- 启用列表可以跨环境组：切组后另一组的模型会同时是「已启用」和 `blocked_reason` 非空，
  合成页的下拉框把这种滤掉（`enabledModels` / `SynthPanel` 都按 `active && !blocked_reason` 筛）。

## 引擎抽象（python/tts_worker/engines）

- `edge`：`edge-tts`，在线合成，零权重。
- `hf-transformers`：`huggingface_hub` 下载快照 + `transformers` 加载，多策略探测推理接口。
  下载完成时会跑一次架构预检（`hf.arch_problem()`：读快照 `config.json` 的 `model_type`，
  比对已安装 transformers 的 `CONFIG_MAPPING`，再看仓库是否自带 `modeling_*.py` / `auto_map`），
  认不出来就在日志里说明「为什么 AutoModel 加载不了」，别等启用时才炸；
  `ARCH_HINTS` 里给已知必须走官方推理代码的架构（如 `breeze`）附一句人话说明。
- `breeze`：Breeze TTS 2 专用。权重照旧走 HF 快照，推理代码在另一个仓库
  （`breezeblue-ai/breeze-tts`），所以 `prefetch()` 会额外拉一份 zipball 摊平到
  `<cache>/breeze-tts`（`options.code_dir` 可覆盖），`load()` 把它追加进 `sys.path` 后按官方 API
  （`breeze_infer.runtime.load_runtime` + `models.fast_streaming.FastBreezeStreamingRuntime`）加载与合成；
  音色既可以是说话人（`S0`），也可以是一句音色描述（`instruction`），克隆则要 `ref_audio` + `ref_text`。
  官方只支持 CUDA：`prefetch()` / `load()` 一进门就 `require_cuda()`，探测不到 CUDA 直接抛
  `EngineError`（说明「不能使用」+ 替代模型），`options.allow_cpu = true` 才放行。
- `coqui`：`coqui-tts` 加载 XTTS v2 / YourTTS（`model.pth` + `config.json` 格式）。
- `kokoro`：`kokoro.KPipeline` 加载 `hexgrad/Kokoro-82M`（`kokoro-v1_0.pth` + `voices/*.pt`）。
  按音色前缀选 `lang_code`（`zf_*` → `z`），一个语言一个 pipeline（G2P 缓存在 pipeline 上）；
  中文 G2P 依赖 `misaki[zh]`。82M，CPU 可实时。
- `chattts`：`ChatTTS.Chat().load(source="local", custom_path=<快照>)` 加载 `2Noise/ChatTTS`，
  音色没有名字：`sample_random_speaker()` 随机采样（每次启动都变），或 `sample_audio_speaker(wav)`
  用参考音频编码；合成走 `infer(..., params_infer_code=InferCodeParams(spk_emb=...))`。
- `qwen-tts`：`qwen_tts.Qwen3TTSModel.from_pretrained()`（只有这个包会注册 `qwen3_tts` 架构）。
  按仓库名判变体：`-VoiceDesign` → `generate_voice_design(text, instruct)`、
  `-CustomVoice` → `generate_custom_voice(text, speaker)`、`-Base` → `generate_voice_clone(text, ref_audio, ref_text)`；
  `device_map` 自动（cuda → mps → cpu），dtype 自动（GPU bf16 / CPU float32）。
- `indextts`：IndexTTS 2。源码来自 `$TTS_HOME/runtime/index-tts`（`internal/source` 下的，或手工 `git clone`），
  `sys.path.insert` 之后 `from indextts.infer_v2 import IndexTTS2`；权重是 HF 的扁平布局
  （`config.yaml` / `gpt.pth` / `s2mel.pth` / `bpe.model` / `wav2vec2bert_stats.pt` / `qwen0.6bemo4-merge/`），
  直接当 `model_dir`。`_layout_problems()` 逐项报缺文件 / 空文件 / Git LFS 指针（<10 KiB 的 `.pth`）；
  必须给参考音频（零样本克隆），可选 `emo_text` / `emo_audio` / `emo_alpha`；采样率 22050。
  **它跑在专用 venv 里**，见「环境组」。
- `external`：占位引擎，服务清单里 `engine = "external"` 的条目（Fish Speech S2 Pro）。
  `prefetch()` / `load()` / `synthesize()` 一律抛 `EngineError`，把 `options.hint` + `options.docs`
  原样带给用户——这些模型必须用官方仓库单独跑，塞进共享 venv 会互相打爆依赖。

新增引擎：继承 `Engine`，实现 `load()` / `synthesize()` / `voices()`，在 `engines/__init__.py` 的工厂里注册，然后在 `models.toml` 里把 `engine` 指向它。

## 前端

- `web/src/api.ts`：所有 HTTP 调用 + SSE 订阅。
- `App.tsx`：模型列表（下载/启用/禁用）、SSE 日志流、15s 兜底轮询、环境横幅。
- `ModelCard.tsx`：默认收起成三行（名字 / `id`·引擎·仓库 / 一句话描述），右上角是「详情 + 动作按钮」，
  点标题展开 tags / 权重 / Hub；模型栏宽度给到 520px 且 `min-width: 0`，长文本折行而不是被裁掉。
  状态点、权重进度条（`weights.percent` / 单文件行）、Hub 探测结果、动作按钮
  （权重没就绪时「启用」压根不渲染，「下载」按状态显示下载 / 下载中… / 继续下载）。
- 「Python 环境」页最上面是「环境组」切换器（`groups.length > 1` 才出现）：每组显示
  python 版本 / venv 目录 / 建没建 / `note` / `problem`，激活中的那组只有「已激活」胶囊。
- 桌面壳的模型卡同理（`desktop/page_models.go`）：`store.expanded[id]` 记展开状态，默认全收起，
  点标题或「详情」切换；`testID` 跟着状态走（`expand-<id>` / `collapse-<id>`），测试才好断言。
- `SynthPanel.tsx`：已启用模型下拉、音色、语速，合成结果用 `<audio>` 播放 `/audio/{file}`；
  `model.clone` 为真时多出「克隆音色」区（参考音频库下拉 + 上传 + 参考文本）。
  音色的同步 effect 依赖 `[modelId, voiceKey]` 而不是 `voices` 数组本身——`voices` 每次轮询
  都是新对象，直接依赖会把用户刚选的音色立刻打回第一个（看起来就是「音色切不了」）。
- `LogPanel.tsx`：实时日志，可复制单行 / 复制全部。
- 桌面壳的日志页把整块列表包在 `View{Selectable: true}`（nsgo 的选区）里，所以能像网页正文那样拖选、Ctrl+A 全选、Ctrl+C 复制；每行「复制」按钮的文字标成 `SelectableOff`，不会被选进去。行 key 用「时间戳 + 内容」而不是下标，否则新日志插到最上面会把每一行都重建，正在拖选的选区下一秒就没了。

开发态 Vite 把 `/api`、`/audio` 代理到 `http://127.0.0.1:8848`；生产态 `go:embed` 之外由
`tts-server` 用 `http.ServeFile` 托管 `web/dist`，找不到文件时回退 `index.html`。

## 失败处理

- Hub 探测失败：只影响卡片信息，不阻塞列表；`refresh=false` 时只读缓存，网络探测一律走后端预热任务。
- Python 依赖缺失：`synthesize` 返回明确错误并提示「下载」，日志里能看到 pip 原文。
- worker 崩溃：请求方收到「worker 已退出」，状态置为 `error`，下次 `activate` 会重启进程。

## 测试

| 命令 | 覆盖 |
| --- | --- |
| `go test ./...` | 后端：清单合并 / 目录布局 / 权重门禁 / 事件去重 / Hub 解析与回退 / API 路由与错误码 / SSE / 参考音频库（内容寻址、目录穿越、wav 时长）/ 源码拉取（镜像回退、截断归档、目录穿越）/ 环境组互斥与激活持久化 |
| `just py-test` | python worker：下载进度聚合、当前文件名、音频往返、克隆参考音频的解析与分派、IndexTTS 的源码定位与权重布局（缺文件 / 空文件 / LFS 指针） |
| `just desktop-check` | 桌面壳：gofmt + go vet + nsgotest 无头 UI 测试（含克隆区：只在 `clone = true` 的模型上出现、选克隆音色时请求不带 `voice`、粘贴路径导入 / 删除；环境组切换器只在多组时出现、点了会 `POST /api/env/activate`） |
| `just web-check` | 前端 `tsc --noEmit` |
