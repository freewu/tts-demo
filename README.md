# TTS Manager

一个可切换 TTS 模型的本地管理器：**Go（net/http 服务端）+ NSGo（Go 原生桌面壳）+ React 前端 + 内置 Python 运行时 + justfile**。

- 一个 UI 里列出所有已注册的 TTS 模型，每张卡只有一个动作按钮：**下载 / 启用 / 禁用**（权重没下完就只给「下载」）。
- 每个模型的 Python 依赖装在**项目自带的 venv** 里，不污染系统的 Python。
- worker 以 JSONL 子进程协议运行，模型崩溃不会带崩主进程，切换模型 = 换一个 worker。
- 内置管理的模型：CPU 就能跑的 `hexgrad/Kokoro-82M`、`2Noise/ChatTTS`、`Qwen/Qwen3-TTS`、`coqui/XTTS-v2`，
  需要 NVIDIA 显卡的 `BreezeBlue/Breeze-TTS-2`（`breeze` 引擎：权重 + 官方推理代码，见下文），
  在线零权重的 `edge-tts`（只在 Windows 上出现）。
- 每张卡右上角有「官网」按钮，直接跳到模型的项目页 / Hub 页面；模型多了可以按
  「已启用 / 权重就绪 / 还没下完 / 本机不可用 / 可克隆」筛，胶囊上带数量。
  `IndexTTS 2` 走自己的独立 venv（见「独立环境（环境组）」），另外还登记了一个「本应用跑不了但值得知道」的
  模型 `Fish Speech S2 Pro`（见「外部模型」）。

```
┌─────────────┐   HTTP/SSE   ┌──────────────┐   JSONL stdio   ┌────────────────┐
│ React 前端   │ ───────────▶ │ Go 服务端     │ ──────────────▶ │ python worker  │
│ (Vite)      │              │ tts-server   │                 │ (每模型一个进程) │
└─────────────┘              └──────────────┘                 └────────────────┘
        ▲                            ▲                                  │
        └── NSGo 桌面壳（Go）走同一套 API ┘                         内置 venv + HF 缓存
```

## 技术栈

| 层 | 选型 |
| --- | --- |
| 服务端 | Go 1.25+（标准库 `net/http` + `go:embed`，唯一依赖 `BurntSushi/toml`） |
| 桌面壳 | Go + [NSGo](https://oneo-me.github.io/nsgo/)（Native UI，Go 版 Native Shell） |
| 前端 | React 18 + TypeScript + Vite |
| 运行时 | Python（uv 优先，回退 `venv` + `pip`），每模型可装不同 extras |
| 任务编排 | `justfile` |

## 目录结构

```
.
├── go.mod                      # module github.com/bluefrog/tts-manager
├── justfile                    # 所有常用入口（just --list）
├── config/models.toml          # 模型清单（可被用户配置覆盖）
├── assets.go / catalog.go      # go:embed：python worker 源码 + 默认模型清单
├── cmd/
│   ├── tts-server/             # HTTP + SSE + 静态资源托管（bin/tts-server）
│   └── tts/                    # `tts` 命令行（bin/tts）
├── internal/
│   ├── core/                   # 门面：list / prepare / activate / synthesize / 权重状态
│   ├── api/                    # 路由、SSE、静态文件、错误码
│   ├── models/                 # 模型清单解析与多来源合并
│   ├── paths/                  # 目录布局（TTS_HOME / venv / 模型缓存 / 产物）
│   ├── pyenv/                  # venv 创建、extras 安装、worker 启动命令
│   ├── pythons/                # 应用内下载托管的 CPython 版本
│   ├── worker/                 # 子进程生命周期 + JSONL 收发
│   ├── hub/                    # HF Hub 元数据探测（官方站 → 镜像）
│   ├── events/                 # 事件总线（环形缓冲 + SSE 广播）
│   └── history/                # 生成记录（产物目录 + sidecar）
├── desktop/                    # NSGo 原生桌面壳（独立 Go module，自带后端探测）
│   └── assets/Icon.png         # 应用图标（scripts/make_icon.py 从 logo.png 生成）
├── logo.png                    # 图标源文件（绿色标记，非正方形，脚本会补成正方形）
├── scripts/                    # 跨平台脚本：dev / desktop / cli / package / clean / doctor / make_icon
├── python/                     # 内置 worker 源码（`go:embed` 打进二进制）
│   └── tts_worker/
│       ├── protocol.py         # JSONL 协议（stdout 防护）
│       ├── engines/            # edge / hf-transformers
│       └── hub_utils.py        # HF_ENDPOINT、快照下载、音色提取
└── web/                        # React 前端
```

## 快速开始

前置：Go 1.25+、Node 18+、Python 3.10+、[`just`](https://github.com/casey/just)。
服务端和桌面壳用的是同一个 Go（`TTS_GO` 可覆盖），不需要 Rust 工具链。

```bash
just doctor       # 先自检 go / node / python / 目录
just setup        # 装前端依赖（Go 依赖首次 build 自己拉）
just env          # 创建 venv 并安装 worker（含所有模型 extras）
just dev          # 后端 :8848 + Vite :5273，起来后自动打开浏览器
just desktop      # NSGo 原生窗口（复用同一个后端）
```

`just dev` 由 `scripts/dev.py` 驱动：先等 `/api/health` 通过再起 Vite，Vite 端口真的开始服务后
再叫浏览器（WSL 下用 `cmd.exe start`，不会开到虚拟屏幕里）；`just dev --no-open`（或
`TTS_NO_OPEN=1`）可以不开。Ctrl-C / SIGTERM 会把两个进程一起收掉
（`just` 自己会额外打印一行 `error: interrupted by SIGINT`，可忽略）。

### Windows 说明

justfile 在 Windows 上使用 `cmd` 作为配方 shell，**不需要 Git Bash / cygpath**；
带逻辑的配方（dev / package / clean / doctor / desktop / **cli**）都是 `scripts/*.py`，
只要求 `python` 在 PATH 里（没有 `python` 时用 `set TTS_PY=py`，`.env` 里写 `TTS_PY=py` 也可以）。

justfile 里没有任何 `cargo`：`just list/prepare/activate/say/settings/history/python-*`
统一走 `scripts/cli.py`，它用 `scripts/goutil.py` 找（必要时自动编）`bin/tts`；
`just desktop` 缺后端时会自己补一次 `just build`。
Go 只剩四条「后端自己的事」：`just build / fmt / lint / test`。

```powershell
just doctor
just setup
just dev
```

两个常见坑：

- `node_modules` 与平台绑定（rollup / esbuild 的原生包不同）。在 WSL 和 Windows 之间来回跑时先
  `just web-reinstall`，否则会看到 `Cannot find module '@rollup/rollup-linux-x64-gnu'` 之类的错误。
- 端口被占用就用 `just dev --port 8850`（或设置 `TTS_PORT`）。Vite 开了 `strictPort`：
  5273 被占会直接失败而不是悄悄换到 5274（那样浏览器打开的还是旧页面）。
  在 WSL 里跑 dev 时 node 是 Windows 进程，WSL 的 Ctrl-C 收不掉它，端口会一直占着——
  `netstat -ano | findstr 5273` 找到 PID 再 `taskkill /F /PID <PID>`。

只想先看看效果、不下载任何模型：

```bash
just say "你好，我是 Kokoro" kokoro-82m zf_xiaoxiao
just server        # 打开 http://127.0.0.1:8848
```

生产态：`just web-build` 之后 `just server`，前端由 Go 直接托管在同一端口（`go:embed` 之外的 `web/dist` 走 `ServeFile`）。

## 常用命令

```
just --list          # 全部命令
just dev             # 后端 + 前端热更新
just python-list     # 解释器清单（系统 / 内置 / uv）
just python-install 3.12  # 下载内置 python
just python-recreate # 用当前解释器重建 venv
just web-build       # 构建前端到 web/dist
just web-reinstall   # 重装前端依赖（换平台后必做）
just doctor          # 环境自检
just env             # 创建 python 环境（默认装所有 extras）
just env-model kokoro-82m  # 只为某个模型装依赖
just list            # 列出模型及状态
just prepare breeze-tts-2
just activate breeze-tts-2
just deactivate breeze-tts-2
just say "文本" breeze-tts-2 <voice> 1.0 out.wav
just probe           # 探测 HF 仓库结构
just desktop         # NSGo 原生桌面壳（会自动构建后端）
just check           # gofmt + go vet + go test + python + 前端 + 桌面壳
```

## 模型

`config/models.toml` 是唯一事实来源，内置九条：

| id | 引擎 | 说明 |
| --- | --- | --- |
| `kokoro-82m` | `kokoro` | `hexgrad/Kokoro-82M`，82M 参数、**CPU 就能实时**，中英日等 8 种语言，需要 `kokoro` extras |
| `chattts` | `chattts` | `2Noise/ChatTTS`，口语对话向（会自己加停顿/语气词），音色随机采样；CPU 能跑但慢（一句话几十秒），需要 `chattts` extras |
| `qwen3-tts` | `qwen-tts` | `Qwen/Qwen3-TTS-12Hz-1.7B-VoiceDesign`，官方 `qwen-tts` 包加载；音色填一句描述即可，需要 `qwen-tts` extras |
| `xtts-v2` | `coqui` | `coqui/XTTS-v2`，零样本声音克隆 + 17 种语言，需要 `coqui` extras |
| `your-tts` | `coqui` | Coqui YourTTS，权重走 coqui 官方 GitHub release（无 HF 仓库），**非商用** |
| `breeze-tts-2` | `breeze` | `BreezeBlue/Breeze-TTS-2`，权重走 HF、推理走官方代码，**必须有 NVIDIA 显卡**（见「关于 BreezeTTS 2」） |
| `edge-tts` | `edge` | 微软 Edge 在线语音，零权重、需要联网；**只在 Windows 上出现** |
| `indextts-2` | `indextts` | `IndexTeam/IndexTTS-2`，情感可控零样本克隆；装在自己的 venv 里（`venv = "indextts2"`），**和共享环境互斥** |
| `fish-s2-pro` | `external` | `fishaudio/s2-pro`，Dual-AR + 80 语言；**gated 权重 + 只支持 NVIDIA（SGLang）**，只登记元数据 |

克隆音色（参考音频）用清单里的 `clone = true` 打开：`xtts-v2` / `your-tts` / `chattts` /
`qwen3-tts`（要换成 `...-Base` 变体才是真克隆）/ `breeze-tts-2`。合成页会多出「克隆音色」一行，
参考音频存在数据目录的 `voices/` 下，所有能克隆的模型共用（详见「克隆音色」一节）。

两条「只在特定环境出现」的规则（另有一条 `hidden = true`：清单里存在、按 id 能调，但不进模型列表）：

* `platforms = ["windows"]`：清单级开关，`edge-tts` 只在 Windows 上被加载，别的系统连列表里都看不到；
* `requires_gpu = true`：本机探测不到 CUDA 时，卡片直接显示「本机不可用」+ 原因，按钮禁用，
  也不会去下那 10 GB 权重（探测走 venv 里的 `torch.cuda.is_available()`，退路是 `nvidia-smi`；
  两条都不可用时算「不确定」，一律放行，不误报）。

`engine = "external"` 的模型（`fish-s2-pro`）是本应用**跑不了但值得知道**的模型：
点「下载」会立刻返回一段说明（为什么不能用共享 venv、官方怎么跑、许可证限制），不会下任何东西。
`indextts-2` 以前也在这类里，现在有了自己独立的 venv 和引擎，见「独立环境（环境组）」一节。

依赖按 extras 分组安装（`uv pip install -e .[<extra>]`），所以 `just env-model edge-tts`
只装 `edge-tts`（几 MB、十来秒）。

* `kokoro-82m` → `kokoro` 组：`kokoro` + **`misaki[en,zh]`**（默认只装 `misaki[en]`，中文 G2P 缺了会念成乱音）；
* `chattts` → `chattts` 组：`ChatTTS`（PyPI 上只有 sdist，装的时候要编译一下）；
* `qwen3-tts` → `qwen-tts` 组：`qwen-tts` 自己会把 `transformers` 钉在 `4.57.3`（和 `breeze` 组同一个版本，不打架）；
* `xtts-v2` / `your-tts` → `coqui` 组（`coqui-tts[codec]` + torch + torchaudio + librosa），
  注意 `coqui-tts` 要求 **Python ≥ 3.10、< 3.15**，解释器太老时先到「Python 环境」页换一个；
* `breeze-tts-2` → `breeze` 组（`torch==2.9.1` / `transformers==4.57.3` / `qwen-tts==0.1.1`，
  官方 requirements 就是这么钉的，会顺带把 venv 里的 transformers 降到 4.57.3——`hf` 组的下限是 4.40，不冲突）。

> **国内网络**：安装走 `uv`/`pip` 自己的配置，应用不额外插手，所以标准环境变量直接生效：
> `set UV_DEFAULT_INDEX=https://pypi.tuna.tsinghua.edu.cn/simple`（或 `PIP_INDEX_URL=...`）
> 再启动服务即可。torch 想装 CPU 版省 2 GB，可加
> `UV_INDEX_URL=https://download.pytorch.org/whl/cpu`（uv 会按包名匹配 index）。
> 同一个 venv 不能并发装包，第二个 `准备` 会在日志里显示「排队等待…」。

用户配置按顺序覆盖内置清单：内置 → `./config/models.toml` → `$TTS_MODELS_FILE` → `$TTS_HOME/config/models.toml`（同 `id` 后者覆盖前者）。

### 关于 BreezeTTS 2

先说结论：**它的权重不可能用 `transformers` 的 `AutoModel` 加载**，所以单独有 `breeze` 引擎。

- 权重里的 `config.json` 写的是 `model_type = "breeze"`（`BreezeForConditionalGeneration`），
  transformers 至今（5.22.0 里也没有）**没有实现这个架构**，`AutoModel.from_pretrained` 必然报
  `... model type breeze but Transformers does not recognize this architecture`；
- 仓库里**没有** `modeling_*.py` / `auto_map`，所以 `trust_remote_code=true` 也救不了；
- 官方推理代码不在权重仓库里，在 `github.com/breezeblue-ai/breeze-tts`（Apache-2.0），
  **只支持 CUDA**，建议 12 GB 以上 NVIDIA 显卡。

`python/tts_worker/engines/breeze.py` 按官方代码接上了：

1. `下载` = 装 `breeze` extras + 下 HF 快照 + **自动拉一份官方推理代码**到
   `$TTS_HOME/cache/breeze-tts`（走 codeload 的 zipball，不需要 git；直连失败会试
   `TTS_BREEZE_MIRROR` / `TTS_PBS_MIRROR` 和内置的两个 GitHub 镜像）；
2. `load()` 把代码目录追加进 `sys.path`，调 `breeze_infer.runtime.load_runtime` 加载权重，再包一层
   `FastBreezeStreamingRuntime`；
3. `synthesize()` 用官方模板（`tts_plain` / `tts_instruction` / `ref_clone_tata` / `ref_edit_tata`）
   逐块收音频，拼成 24 kHz 单声道 wav。

音色的三种玩法，和官方 CLI 参数一一对应（`[models.options]`，或直接改「音色」）：

| 想要 | 怎么给 |
| --- | --- |
| 固定说话人 | 音色填 `S0` / `S1`（或 `options.speaker`） |
| 音色描述（voice design / voice direction） | 音色直接填一句话（或 `options.instruction`），`cfg_scale = 4` 效果更好 |
| 零样本克隆 | `options.ref_audio` + `options.ref_text`（必须成对，且音频要存在） |

```toml
[models.options]
speaker = "S0"
instruction = "Speak slowly with a restrained, serious tone."
ref_audio = "D:/videos/ref.wav"     # 与 ref_text 成对
ref_text = "参考音频的准确文字稿"
cfg_scale = 4.0                     # voice design / direction 时放大更好
seed = 42
code_dir = "E:/tools/breeze-tts"    # 手动 clone 的官方代码（不给就自动下）
```

> **没有 CUDA 时直接拒绝**：`prefetch()` / `load()` 一进门就调 `require_cuda()`，
> 探测到 `torch.cuda.is_available() == False` 就抛 `EngineError`，文案里写明「BreezeTTS 2 不能使用」、
> 探测结果、以及能用的替代方案（`kokoro-82m` / `chattts` / `xtts-v2` / `edge-tts`）。
> UI 侧还有一层：`requires_gpu = true` 且本机探测不到 CUDA 时，卡片直接显示「本机不可用」+ 原因，
> 按钮禁用——**连权重都不会去下**。真要在 CPU 上硬试，加 `allow_cpu = true`（速度自担）。

另外，如果有人把 `breeze-tts-2` 的 `engine` 改回 `hf-transformers`，`hf.py` 的架构预检
（`arch_problem()`：读快照 `config.json` 的 `model_type`，比对已安装 transformers 的 `CONFIG_MAPPING`，
再看仓库是不是自带 remote code）会在**下载完成时**就打出上面这段诊断，别等 10 GB 下完才发现加载不了。

推理细节可以按模型覆盖（`[models.options]`）：

```toml
device = "auto"          # auto | cpu | cuda | mps
dtype = "auto"           # auto | float32 | float16 | bfloat16
trust_remote_code = true
threads = 8
local_dir = "/path/to/weights"
```

> 国内网络访问 huggingface.co 通常不通。可设置镜像后再准备模型：
>
> ```bash
> export HF_ENDPOINT=https://hf-mirror.com
> just prepare breeze-tts-2
> ```
>
> `HF_ENDPOINT` 同时用于元数据探测、快照下载和 HF 缓存路径（`runtime/cache/hf`）。
> 探测失败不会阻塞 UI，模型卡片上会显示原因。

### 关于 Kokoro / ChatTTS / Qwen3-TTS

这三个都能在 **CPU 上出声**，但各自的官方加载方式都不一样，所以各有一个引擎（不共用 `hf-transformers`）：

| 模型 | 引擎 | 为什么不能走 `hf-transformers` | 音色怎么给 |
| --- | --- | --- | --- |
| Kokoro-82M | `kokoro` | 权重是 `kokoro-v1_0.pth` + 54 个 `voices/*.pt`，加载要 `kokoro.KPipeline`，G2P 在 `misaki` 里 | `zf_xiaoxiao` 这类音色 id；前缀决定语言（`z` 中文 / `a` 美英 / `b` 英英） |
| ChatTTS | `chattts` | 权重是 GPT + DVAE + Vocos + Decoder 四件套，加载要 `ChatTTS.Chat().load(source="local", custom_path=...)`，还会校验 sha256 | 没有名字：`random`（默认，随机采样嵌入）、一段 `spk_emb` 字符串、或一个参考 wav 的完整路径 |
| Qwen3-TTS | `qwen-tts` | `config.json` 的 `model_type = "qwen3_tts"` 只由 PyPI 的 `qwen-tts` 注册（`AutoConfig.register`），裸 `AutoModel` 认不出来 | 按变体：VoiceDesign 填一句描述，CustomVoice 填内置说话人，Base 配 `ref_audio` + `ref_text` |

```toml
# Kokoro：强制 CPU / 换设备
[models.options]
device = "cpu"

# ChatTTS：口语化程度与语速提示词
[models.options]
temperature = 0.3
repetition_penalty = 1.05
prompt = "[speed_5]"

# Qwen3-TTS：想换变体就改 repo（...-CustomVoice / ...-Base），0.6B 的小号更适合小显存
[models.options]
language = "Chinese"
# speaker = "Vivian"
# ref_audio = "D:/ref.wav"
# ref_text = "参考音频的文字稿"
```

几个实操提醒：

* Kokoro 中文必须装到 `misaki[zh]`（`kokoro` extra 里已经带上），只装默认的 `misaki[en]` 会把中文念成乱音；
* ChatTTS 的「音色」没有稳定名字，随机采样意味着**每次启动音色都不一样**；想固定就把它打印出来的
  `spk_emb` 字符串粘到音色里（或者给一段 3~10 秒的干净参考 wav）；
* ChatTTS 的音色克隆在 CPU 上不便宜、也不稳定：它的音频 prompt 编码越长，GPT 越容易第一步就吐
  eos（结果就是空音频），所以我们只取参考音频的**前 3 秒**，并且克隆时**不带** `[speed_5]`
  这类提示词（带了实测只出 0.2 秒，且几乎静音）。生成不出声音时会直接报「换一段 3~10 秒的
  干净人声」，而不是像以前那样空转十六分钟再抛 `RecursionError`；
* Qwen3-TTS 默认用 GPU（`bfloat16`），CPU 上退回 `float32`：能跑，但 1.7B 在 CPU 上明显慢，想要快就换 0.6B。

### 独立环境（环境组）：IndexTTS 2

依赖和共享环境**不可能共存**的模型，清单里用 `venv = "<组名>"` 指到一个独立 venv：

```toml
[[models]]
id = "indextts-2"
engine = "indextts"
venv = "indextts2"     # 专用环境的目录名，空/不写 = 共享环境
python = "3.11"        # 这组要的 python 版本（共享环境是 3.12）
source = "runtime/index-tts"   # 官方源码放哪（相对 $TTS_HOME）
```

* 共享环境还是 `$TTS_HOME/venv`，专用环境是 `$TTS_HOME/venvs/<组名>`，两边互不覆盖；
* **同一时间只有一组是激活的**（`$TTS_HOME/config/env.toml` 里的 `active = "indextts2"`），
  切过去之后别的组的模型在列表里直接显示「不可用」+ 原因（"breeze 用的是「共享环境」，
  当前激活的是「IndexTTS 2 专用环境」…"），点启用会被拦下；
* 切回来不用重装：两边的 venv 都留在磁盘上，只换了指针；
* 界面：「Python 环境」页最上面一块「环境组」，每组显示 python 版本、venv 目录、建没建、
  缺什么（比如本机没有 python 3.11 就提示先下载一个）；
* 接口：`POST /api/env/activate {"venv": "indextts2"}`（空串 = 切回共享环境），
  `GET /api/env` 与 `GET /api/python` 都会带 `groups` 数组。

IndexTTS 2 这条链路完全在应用内：

1. 清单里钉了官方仓库和版本（`options.source_repo` / `source_ref = "v2.0.0"`）；
   点「下载」先取源码 tarball（`ghfast.top` → `ghproxy.net` → 直连，可用 `TTS_GH_MIRROR` 覆盖），
   解到 `$TTS_HOME/runtime/index-tts` 并写一个 `.tts-source.json` 标记；手工 `git clone` 到同一路径也认；
2. 权重走 HF `IndexTeam/IndexTTS-2`（非 gated，22 个文件，扁平布局：`config.yaml` /
   `gpt.pth` / `s2mel.pth` / `bpe.model` / `wav2vec2bert_stats.pt` / `qwen0.6bemo4-merge/`），
   直接当 `model_dir` 用，不拼 `checkpoints/`；
3. 依赖靠官方仓库自己的 `pyproject.toml`（`pip install -e $TTS_HOME/runtime/index-tts`），
   不写进我们的 extras——否则 torch 2.8 / transformers 4.52 会跟着装进共享环境；
4. 合成必须有参考音频（它没有内置说话人，全靠零样本克隆），可选 `emo_text` / `emo_audio` / `emo_alpha`；
   采样率 22050。

### 外部模型（Fish Speech S2 Pro）

`fish-s2-pro` 的清单条目里 `engine = "external"`，含义是：**本应用不下载、不加载、不合成**，
点「下载 / 启用」会立刻返回一段说明（`options.hint` + `options.docs`），而不是先花几十 GB 流量再报个看不懂的 `ImportError`。

| 模型 | 为什么进不来 | 官方怎么跑 |
| --- | --- | --- |
| `fishaudio/s2-pro` | 官方推理是 `fish-speech` 仓库里的 **SGLang** 引擎，只吃 NVIDIA + CUDA graph；权重还在 HF 的 **gate** 后面（研究许可、非商用，要登录同意条款） | `git clone github.com/fishaudio/fish-speech` → 按 README 装 SGLang → 设 `HF_TOKEN` 后 `huggingface-cli download fishaudio/s2-pro` |

清单里这条的 `[models.options] hint` 就是上面「官方怎么跑」的完整命令，改 toml 就能换文案。

### 克隆音色（参考音频）

零样本克隆的模型都只要一段 3~15 秒的干净录音，所以界面上统一成一个「参考音频库」：

* 存放位置：`<data dir>/voices/`（`GET /api/voices` 会连目录一起返回）；
* 上传方式：web 端点「上传参考音频」直接传文件（`POST /api/voices`，multipart 字段名 `file`）；
  桌面壳点「选择音频文件…」弹系统文件选择框（`comdlg32!GetOpenFileNameW`），选完自动导入；
  也可以点「● 录制声音」用话筒现录一段（MCI 的 `waveaudio` 设备，固定 24kHz / 16bit / 单声道，
  再点「■ 停止录音」就入库并选中，临时 wav 入库后自动删掉）；
  也可以把完整路径粘进输入框点「导入路径」（同一个接口，`application/json {"path": "D:/ref.wav"}`）；
  过滤串必须自己拼 UTF-16（`名字\0模式\0…\0\0`）：`syscall.UTF16PtrFromString` 遇到中间的 NUL
  直接返回 `EINVAL`，把它转成指针会变成「点了没反应、不弹窗」；对话框在锁住的 OS 线程上弹
  （`runtime.LockOSThread` + `CoInitializeEx(STA)`），`CommDlgExtendedError` 非 0 时不再当取消，
  会明确报错；
* **不是 wav 会先转成 wav**：手机录音的 m4a、网上下的 mp3 都直接选，服务端转成
  16bit PCM 单声道 wav 再入库（解码器排队：`soundfile` → 标准库 `wave` → 系统 `ffmpeg`，
  三个都没有就明确报错）。转换过程打进「日志」页，状态栏显示「正在导入参考音频…」；
  命令行同样可用：`python -m tts_worker convert --in ref.m4a --out ref.wav`；
* 内容寻址：文件名是 `clone-<sha1 前 12 位>.<ext>`，同样内容重复上传不会产生第二份；
  上限 32 MiB，可转的格式包括 `.wav/.mp3/.m4a/.flac/.ogg/.opus/.aac/.wma/.aiff/.amr`；
* 每条取样右边有「▶」可以**试听**（`GET /api/voices/{id}/audio`，走 `http.ServeFile`
  所以带 Range，前端 `<audio>` 和桌面壳的 MCI 都能拖进度条）；列表按**入库时间**倒序，
  不沿用源文件的 mtime —— 导入一段去年录的音频不会掉到列表最后（那看起来像「选中的取样被换掉了」）；
* **参考文本按取样各记各的**：从 A 切到 B 不会把 A 的文字稿留在框里（文本配错音色就不对了），
  切回 A 文字还在。
* 合成时前端只传 `ref_audio = <文件名>`（可选 `ref_text`），`core` 负责换成绝对路径塞进
  worker 的 `extra`，前端拿不到也传不了任意路径（`Resolve()` 会挡掉目录穿越）；
* 哪些模型能用由清单的 `clone = true` 决定，给不支持克隆的模型传 `ref_audio` 会被 400 拒绝
  （不会为了报这个错去下载/加载模型）；
* 各引擎怎么用这段音频：
  * `coqui`（XTTS v2 / YourTTS）→ `speaker_wav`，忽略内置说话人；
  * `chattts` → `sample_audio_speaker()` 编出 `spk_smp`（**不是** `spk_emb`：两套编码格式
    互斥，塞错就是 `lzma.LZMAError: Corrupt input data`），配 `txt_smp` 一起喂；
  * `qwen-tts` → `...-Base` 变体走 `generate_voice_clone(ref_audio, ref_text)`；
  * `breeze` → 官方 request 的 `ref_audio_path` + `ref_text`（**两个必须成对**，缺文字稿会明确报错）。

参考音频优先于内置音色：选了克隆音色，合成页的音色下拉会锁住（提示「用克隆音色」），
要切回内置音色点「不用克隆」即可。命令行同样能克隆：`tts say "文本" --model xtts-v2 --ref-audio clone-0123456789ab.wav`
（`--ref-audio` 吃库里的 id 或本机绝对路径，`--ref-text` 给文字稿）。

### 关于 Coqui（XTTS v2 / YourTTS）

这两个模型不能用 `hf-transformers` 引擎——它们的权重是 coqui 自己的格式（`model.pth` +
`config.json` + `speakers_xtts.pth`），得交给 `TTS` 包加载，所以单开一个 `coqui` 引擎：

- `xtts-v2` 有 HF 仓库（`coqui/XTTS-v2`），下载走本项目的快照逻辑（可续传、可上报进度），
  下完再用 `TTS(model_path=..., config_path=..., speakers_file_path=...)` 加载。
  **官方发布格式**（`library_name = coqui`，18 个文件，~2.0 GB）里真正缺一不可的是
  `model.pth`（1.87 GB 权重）、`config.json`（Coqui 自己的 trainer 配置，不是 transformers 的那种）、
  `vocab.json`（BPE 词表）、`speakers_xtts.pth`（58 个内置说话人）；`dvae.pth` / `mel_stats.pth` /
  `samples/` 是历史遗留和示例音频，缺了也能跑。所以：
  * 结构提示认 `library_name=coqui` 和这套文件组合，不会被 `config.json` 误判成 transformers；
  * 下载完 / 加载前会按上面四个文件逐个点验，并按**内容**查 Git LFS 指针
    （不能按大小猜：`mel_stats.pth` 本来只有 1067 字节），有问题直接说「缺哪个」和「点继续下载」，
    不会让用户去看 `torch.load` 的 `UnpicklingError: invalid load key 'v'`。
- `your-tts` **没有 HF 仓库**，`repo` 留空：权重由 `coqui-tts` 自己从官方 GitHub release 下载
  （`tts_models--multilingual--multi-dataset--your_tts.zip`，约 1.5 GiB，首次加载会等一会儿）。
  它的许可证是 **CC BY-NC-ND 4.0（不能商用）**，`tags` 里标了 `non-commercial`。
- 音色（`voice`）：给一个 **wav 路径**就是零样本克隆（`speaker_wav`），给内置说话人名就是选
  `speaker`；都不给就用 `options.speaker_wav`，再没有就退到第一个内置说话人。
  `your-tts` 没有内置说话人，必须提供参考音频，否则报错提示。
- 语言：`option.language` 优先，其次看文本里有没有 CJK（→ `zh-cn`），再退 `en`。
- `coqui-tts` 的 wheel 要求 **Python ≥ 3.10、< 3.15**；`torch` / `torchaudio` / `librosa`
  会和 `hf` 组共用，两个都装不会重复下载。
- torchaudio 2.9 起音频解码挪给了 `torchcodec`（还要另外装 FFmpeg 的 DLL），没装的话
  `import TTS` 直接 `ImportError`。所以 `coqui` 组装的是 **`coqui-tts[codec]`**：`torchcodec`
  的版本由 coqui 自己钉，跟着环境里的 torch 走，我们不去硬降 torch。
  老环境里 `import TTS` 报 torchcodec 时，接口会把 coqui 判成「依赖缺失」，重新点「下载」即可补上。

### 权重下载与启用门槛

「下载」= 装 python 依赖 + 下载权重（桌面/Web 上不再有单独的「准备」按钮），下载过程有进度：worker 逐文件上报
`bytes / total_bytes / files_done / files_total / file / file_bytes / file_total_bytes`，
Go 侧聚合成 `/api/models` 里每个模型的 `weights` 字段，三端（Web / NSGo 桌面壳 / CLI）都能看到。

模型卡默认**收起成三行**（名字 · `id`/引擎/仓库 · 一句话描述），右上角固定放着「详情 + 动作按钮」，
点标题或「详情」才展开 tags / 仓库 / 语言 / 权重 / Hub 这些细节；正在下载的卡片在收起状态也会显示一根细进度条，
不会让人以为卡住了。

展开后的进度区是**两行**：

1. `3/12 文件 · 1.2 GiB / 2.8 GiB · 42%`
2. `model-00001-of-00002.safetensors · 512 MiB / 1.0 GiB · 50%`（当前文件自己的进度，`downloading` 时才出现）

文件名是 worker 自己抓的：新版 `huggingface_hub` 的 `snapshot_download()` 会把每个文件的 tqdm
换成内部聚合条（`desc` 只剩 "Downloading bytes"），文件名就丢了；所以 `hub_utils.snapshot()`
改成逐个文件走 `hf_hub_download()`，把真文件名挂到进度条上——`.incomplete` 续传照旧。

**多个文件并行下**（默认 4 路）：先下体积最大的文件（尾巴由它决定），下载中进度行的
done 是各文件之和，「当前文件」固定显示体积最大那条，不会一秒换一个名字；同时下超过 1 个文件时
消息里会补一句 `2 个文件并行`。并发数优先级是清单里的 `max_workers` > 环境变量
`TTS_DOWNLOAD_WORKERS` > 默认 4（上限 8）。

> `huggingface_hub` 0.3x 的 `hf_hub_download()` 已经不吃 `tqdm_class=` 了，而且 worker 的 stderr
> 是管道、tqdm 会把自己 disable（连 `n` 都不累加）。所以进度是靠临时替换
> `huggingface_hub.utils.tqdm.tqdm` + 子类自己记字节实现的，下完就换回去；日志里不会再有
> 「当前 huggingface_hub 不支持进度回调，改为无进度下载」。

**权重没下完不能激活**。激活只做「加载」，不再偷偷触发下载：

- `weights.state`：`missing`（没开始）· `downloading`（进行中）· `partial`（下了一半）· `ready`（可以激活）。
- 判定「下完」只认 `$TTS_HOME/models/state/<id>/ready.json`（准备成功时写入，`repo` 与缓存目录要对得上）；
  只看缓存目录存在会在下载中断时误判，之前就是这么踩的。
- 未就绪时模型卡**没有「启用」按钮**（不是禁用，是压根不渲染），后端 `POST /api/models/{id}/activate`
  也返回 **409**，消息里带上「已下载 1.2 GiB / 2.8 GiB（42%），先点下载把权重下完」；
  `edge-tts` / `your-tts` 这类没有 HF 仓库的模型直接算就绪。
- 下载中断不用重下：huggingface_hub 的 `.incomplete` 文件会续传，UI 上按钮变成「继续下载」，
  进度条读的还是磁盘实际字节。
- 装依赖那一步没有百分比（`pip` 只吐行日志），卡片上照样有一条**不确定态进度条**（半透明满格），
  并附「开始下载 · 已 1 分 20 秒」，免得看起来像卡死。
- 模型现在可以**同时启用多个**：启用只是把 worker 拉起来，不排斥别的模型。
  「合成」页是一个**下拉**，只列已启用的模型；一个都没启用时直接提示去「模型」页启用。
- 启用状态**会记住**：写在 `$TTS_HOME/config/state.toml`（`enabled = ["xtts-v2", ...]`），
  重启后照旧是「已启用」，不用每次都点一遍；但**不会在启动时把模型加载进内存**
  （XTTS 1.9 GB、大模型几十 GB），第一次合成时再加载，卡片上写的是「已启用（第一次合成时会自动加载）」。
  切环境组（或重建 venv）只会把 worker 卸下来、不改启用的列表，切回去还是那几个；
  点「禁用」才会从列表里去掉，`POST /api/deactivate-all`（全部禁用）连记录一起清空。
- 合成请求本身没有进度事件，所以「合成」页给的是**不确定态进度条 + 已耗时**，完成后自动写进
  「生成记录」。

### 设置与生成记录

「设置」页（Web 抽屉 / 桌面左侧导航）可以改两个目录，**留空即用默认**：

| 设置项 | 默认 | 说明 |
| --- | --- | --- |
| 权重目录 | `$TTS_HOME/models` | 同时作为 `HF_HOME`，换目录后旧权重不会跟过来 |
| 生成音频目录 | `$TTS_HOME/cache/out` | 产物与 sidecar 都写这里，改完对下一次合成立刻生效 |

改动落在 `$TTS_HOME/config/layout.json`，API 是 `GET/PUT /api/settings`（`null`/不传 = 不动，
空串 = 恢复默认，相对路径直接报错）。

「生成记录」列出产物目录里的音频（新的在前，最多 200 条），每条带模型 / 音色 / 时间 / 时长 / 体积，
可以**播放**和**删除**。播放不再依赖后端：桌面壳在 Windows 上走 **MCI（winmm）**，
wav / mp3 都能放 —— 以前用 `Media.SoundPlayer` 只认 wav，edge-tts 的 mp3 点播放就是「没反应」。
合成成功时会在音频旁边写一个 `xxx.wav.json` sidecar（模型/音色/文本/采样率/时长），
没有 sidecar 的老文件照样列出来，只是元信息为空。

### 添加新模型

1. 在 `config/models.toml` 追加一条 `[[models]]`（id / name / engine / repo / extras / voices）。
2. 若引擎是新的，在 `python/tts_worker/engines/` 加实现并在 `engines/__init__.py` 注册。
3. `just env` 重装 extras，UI 里「准备」即可。

## HTTP API

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/health` | 健康检查 |
| GET | `/api/info` | 版本、数据目录、清单来源、HF endpoint |
| GET | `/api/models?refresh=true` | 模型列表 + 环境状态（`refresh` 强制重新探测 Hub） |
| GET | `/api/models/{id}` | 单个模型 |
| POST | `/api/models/{id}/prepare` | 装依赖 + 下载权重 |
| POST | `/api/models/{id}/activate` | 启用（可同时启用多个；必要时自动 prepare） |
| POST | `/api/models/{id}/deactivate` | 释放 worker |
| POST | `/api/deactivate-all` | 释放全部 |
| GET · PUT | `/api/settings` | 权重目录 / 产物目录（`""` = 恢复默认） |
| GET | `/api/history?limit=n` | 生成记录（扫产物目录 + sidecar） |
| DELETE | `/api/history/{file}` | 删一条记录（音频 + sidecar） |
| POST | `/api/synthesize` | `{model, text, voice?, speed?, ref_audio?, ref_text?}` → **202** + `{job:{id,state}}`（异步排队） |
| GET | `/api/synthesize/{id}` | 查一个合成任务：`state` = `queued`/`running`/`done`/`failed`，`done` 时带 `result`（同 `SynthResponse`） |
| GET | `/api/synthesize?limit=n` | 最近的合成任务（新 → 旧，只留 20 条） |
| GET | `/api/env` · POST `/api/env/setup` | 查看 / 准备 Python 环境（`groups` 是环境组） |
| POST | `/api/env/activate` | 切换环境组：`{"venv": "indextts2"}`，空串 = 共享环境 |
| GET · POST | `/api/voices` | 克隆音色库：列表 / 上传（multipart `file` 或 `{"path": ...}`，非 wav 自动转码） |
| GET | `/api/voices/{id}/audio` | 试听一条参考音频（带 Range，直接当 `<audio src>` 或交给 MCI） |
| DELETE | `/api/voices/{id}` | 删一条参考音频 |
| GET | `/api/hub/{owner}/{repo}` | 探测 HF 仓库（文件、体积、结构提示） |
| GET | `/api/logs` · `/api/events` | 历史日志 / SSE 实时事件 |
| GET | `/api/python` | 解释器清单 + 应用内托管版本 |
| GET | `/api/python/versions` | 可下载的 CPython 版本（python-build-standalone） |
| POST | `/api/python/{install,remove,select,recreate}` | 下载 / 删除内置版本、切换基础解释器、重建 venv |
| GET | `/audio/{file}` | 合成的音频（wav / mp3） |

合成是**异步**的：`POST` 只排队并立刻返回 202 + 任务 id，长文本跑十几分钟也不会被
浏览器 / 反向代理 / `http.Client` 的超时掐断 —— 客户端拿着 id 轮询就行了。

```bash
# 1) 排队，拿 job id
JOB=$(curl -s localhost:8848/api/synthesize -H 'content-type: application/json' \
  -d '{"model":"edge-tts","text":"你好","voice":"zh-CN-XiaoxiaoNeural","speed":1.0}' \
  | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
# 2) 轮询到 done，result 里有 audio_url
curl -s "localhost:8848/api/synthesize/$JOB"

# 克隆音色：先把参考音频传进库，拿到的 id 当作 ref_audio 用
curl -s localhost:8848/api/voices -F 'file=@ref.wav'
curl -s localhost:8848/api/synthesize -H 'content-type: application/json' \
  -d '{"model":"xtts-v2","text":"你好","ref_audio":"clone-0123456789ab.wav"}'
```

## CLI

```bash
tts list [--refresh]        # 模型与状态
tts info                    # 运行时信息
tts env [--setup] [--model] # python 环境
tts prepare <model>         # 装依赖 + 下载权重
tts activate <model>        # 启用模型（可同时启用多个）
tts settings --models-dir D:\tts-models --out-dir D:\tts-out
tts history --limit 20      # 生成记录
tts deactivate [<model>]
tts say "文本" --model kokoro-82m --voice zf_xiaoxiao --speed 1.0 -o out.wav  # 不写 --model 就用当前启用的
tts say "文本" --model xtts-v2 --ref-audio clone-0123456789ab.wav   # 克隆音色
tts serve --port 8848
```

## 数据目录

默认 `./.runtime`（相对仓库根），可用 `TTS_HOME` 覆盖：

```
$TTS_HOME/
├── venv/                 # 共享环境的 venv
├── venvs/<组名>/         # 专用环境（如 venvs/indextts2），同一时间只有一组激活
├── runtime/index-tts/    # IndexTTS 2 的官方源码（点「下载」自动取，也可以手工 git clone 进来）
├── python/               # 从二进制里解包出来的 worker 源码
├── models/               # 模型权重（可配 HF_HOME 指向别处）
│   └── state/<id>/ready.json  # 权重下载完成标记，没有它不许激活
├── cache/{hf,out}/       # HF 缓存、合成结果（可在「设置」页改位置）
├── config/layout.json    # 自定义权重目录 / 产物目录（没有就是默认）
├── logs/                 # 运行日志，按天一个文件：2026-10-30.log
├── voices/               # 克隆音色的参考音频（界面里「克隆音色」上传的就是这里）
├── config/env.toml       # active = "<组名>"：当前激活的环境组（没这文件就是共享环境）
├── config/state.toml     # enabled = ["xtts-v2"]：上次启用了哪些模型（重启后自动恢复，合成时才加载）
└── config/models.toml    # 用户模型清单（可选）
```

相关环境变量：`TTS_HOME`、`TTS_PORT`、`TTS_MODELS_FILE`、`TTS_PYTHON`、
`HF_ENDPOINT`、`HF_HOME`、`HF_HUB_CACHE`、`TTS_HF_OFFLINE`、
`TTS_PBS_MIRROR`、`TTS_BREEZE_MIRROR`（breeze 引擎拉官方代码的镜像，不设就复用 `TTS_PBS_MIRROR`）、
`TTS_PBS_TAG`、`GITHUB_TOKEN`、`HF_TOKEN`（下 gated 权重时用）、
`TTS_NO_PREWARM`（跳过启动时的 Hub 预热探测）、
`TTS_GH_MIRROR`（源码 tarball 的镜像前缀，逗号分隔，如 `https://ghfast.top/`）、
`TTS_INDEXTTS_SRC`（IndexTTS 2 官方源码目录，覆盖清单里的 `source`）、
`TTS_DOWNLOAD_WORKERS`（权重并行下载的文件数，默认 4，上限 8；清单里的 `max_workers` 优先）。

日志除了推到界面（日志页 / SSE）之外，还会同步落到 `$TTS_HOME/logs/yyyy-mm-dd.log`：
一行一条，`时间  级别  来源  内容`，跨天自动换文件，出问题直接把当天那个文件发出去就行。
下载进度行会去重（同一阶段同一个百分比只写一次），不会把真日志冲掉。

## Python 版本管理

应用既可以用系统 python，也可以自己下载并托管独立版本（互不影响，删掉数据目录即彻底干净）。

| 位置 | 说明 |
| --- | --- |
| `$TTS_HOME/pythons/<版本>/` | 应用下载的 CPython（python-build-standalone `install_only`），一个版本一个目录 |
| `$TTS_HOME/venv/` | worker 的虚拟环境（共享环境），基础解释器由下面的选择决定 |
| `$TTS_HOME/venvs/<组名>/` | 专用环境的 venv（`venv = "<组名>"` 的模型），各自记录 `.tts-base.txt` |
| `$TTS_HOME/config/python.toml` | `base = "..."`，留空表示自动探测系统 python |

- **自动探测**：PATH 里的 `python3` / `python`、Windows 的 `py -3` 与
  `%LOCALAPPDATA%\Programs\Python\*`、pyenv-win / scoop shims、uv 托管目录。
- **应用内下载**：从 `astral-sh/python-build-standalone` 拉取 `install_only` 包并解压，
  直连 GitHub 失败会自动尝试镜像（`TTS_PBS_MIRROR` 可自定义）。
- **切换后**：venv 不会自动重建（避免误删环境），界面会提示"重建 venv"，
  点一下即可用新解释器重装依赖。

Web UI：顶栏「Python 环境」抽屉里可以选择解释器、下载/删除内置版本、重建 venv。
命令行等价操作：

```bash
just python-list                 # 列出解释器 + 内置版本 + 当前选择
just python-versions             # 可下载版本
just python-install 3.12         # 下载并安装内置 CPython 3.12.x
just python-use "<解释器路径>"    # 选用它
just python-recreate             # 重建 venv 并重装依赖
just python-use-system           # 回到系统 python
just python-remove 3.12.16       # 删除内置版本
```

## 桌面壳（NSGo / Go）

`desktop/` 是一个独立的 Go module，UI 用 [NSGo](https://oneo-me.github.io/nsgo/) 直接画原生控件，
业务逻辑**完全复用** Go 的 `tts-server`（同一套 HTTP/SSE API，不重复实现模型与 venv 管理）：

```bash
just icon             # 从 logo.png 重新生成各端图标（需 Pillow）
just desktop          # 装前端 + debug 后端，再开窗口（后端没在跑就自己拉起）
just desktop-build    # 打包到 bin/tts-manager-desktop(.exe)
just desktop-check    # gofmt + go vet + 无头 UI 测试（nsgotest 真实布局）
just desktop-fmt      # 只格式化 desktop/ 的 Go 代码
```

这三条都走 `scripts/desktop.py`。**WSL 下会切到 `cmd.exe` 里的 Windows Go**：
WSL 自带的 `go` 是 Linux 版，编出来的二进制没有窗口（而且 WSL 的 GOMODCACHE 里没有 nsgo、
DNS 常常也不通，`just desktop` 只会甩一堆 `dial tcp: lookup goproxy.cn: connection refused`）。
Windows / 原生 Linux / macOS 直接透传系统 `go`（`TTS_GO` 可覆盖）。

图标：`logo.png`（273×256，绿色标记）经 `scripts/make_icon.py` 居中补成正方形，
产出 `desktop/assets/Icon.png`（1024²，`go tool nsgo build` 链接进 exe / 生成 macOS `.icns` /
放到 linux 二进制旁边）和 `web/public/{logo,apple-touch-icon}.png`（站点 favicon 与左上角品牌图，
桌面壳侧栏的品牌图也是同一份 `go:embed`）。

启动顺序：先 `GET /api/health`；已经在跑（例如 `just dev`）就直接连，否则在
`bin/` / 同目录 / `PATH` 里找 `tts-server` 并拉起，
退出时连它的 python worker 一起收掉。可用环境变量覆盖：

| 变量 | 作用 |
| --- | --- |
| `TTS_API` | 直连指定后端，例如 `http://127.0.0.1:8848` |
| `TTS_SERVER` | 指定 `tts-server` 可执行文件路径 |
| `TTS_NO_SPAWN` | 只连不拉：不自动启动后端（测试用） |
| `TTS_NO_PLAY` | 不真正调用系统播放器（测试用） |
| `TTS_GO` | justfile 里用的 go 可执行文件 |
| `TTS_NO_PREWARM` | 跳过启动时的 Hub 预热探测（离线/测试） |

**后端不出黑框**（Windows）：桌面壳是 `-H=windowsgui` 编的，但 `tts-server` 和收进程树用的
`taskkill` 都是控制台程序，直接 `Start()` 会各自新开一个 cmd 窗口。所以这两处都带
`SysProcAttr{HideWindow: true, CreationFlags: CREATE_NO_WINDOW}` 起（`desktop/spawn_windows.go`，
非 Windows 返回 nil）；后端再用 `CREATE_NO_WINDOW` 传给 uv / python worker，一路都不会闪窗。

**托盘与单实例**（Windows）：关窗口只是收进托盘，后端和 python worker 继续跑，点托盘图标
（或再启动一次应用）就能把窗口叫回来；真正退出走托盘右键的「退出」。
托盘图标不在时不会把窗口藏起来（免得藏没了），关窗口照旧退出应用。
应用只跑一个实例：第二个进程发现端口 47821 上已经是自己人，就把那个窗口叫到前面然后自己退出，
不会出现两个窗口抢同一个后端；端口被别的程序占着时照常启动，不拦用户。

界面六页，左侧导航按使用顺序排（每项带 lucide 图标）：

| 顺序 | 页面 | 内容 |
| --- | --- | --- |
| 1 | **合成** | 已启用模型下拉（就地展开）、音色、语速、试听 + 合成进度条 |
| 2 | **模型** | 下载 / 启用 / 禁用、权重下载两行进度、状态与 Hub 探测、tags |
| 3 | **生成记录** | 播放 / 删除 / 打开目录 |
| 4 | **Python 环境** | 解释器清单、应用内下载、重建 venv |
| 5 | **日志** | 进度与错误，2 秒刷新；**正文可直接拖选**（跨行、Ctrl+A 全选、Ctrl+C 复制），**「复制全部」整段复制，每行右侧「复制」单条复制**；同一份内容还会落到 `$TTS_HOME/logs/yyyy-mm-dd.log` |
| 6 | **设置** | 权重目录 / 产物目录 |

页面都是整页滚动（高度链一路 `Pct(100)` + `FlexShrink`，不是靠内容撑开），提示统一走右下角
Toast（`Position: Fixed`，不占布局，可手动关）。
测试分三层，默认都跑无头 UI（`nsgotest`）：

| 命令 | 覆盖 |
| --- | --- |
| `just test` | 后端单测（清单合并 / 目录布局 / 权重门禁 / Hub 解析与端点回退 / API 错误码与 SSE） |
| `just py-test` | python worker 单测（下载进度聚合 / 当前文件名 / 音频往返） |
| `cd desktop && go test ./...` | 假后端 + 真实交互（列表 / 权重门禁 / 启用 / 合成进度 / 设置 / 生成记录 / 解释器页） |
| `TTS_API_PROBE=http://127.0.0.1:8848 go test -run TestReal ./...` | 真实后端契约 + 真实数据渲染 |
| `TTS_SPAWN_PROBE=1 go test -run TestSpawnRealBackend ./...` | 连不上时自动拉起 `tts-server` 的进程管理 |

## 已知限制

- `BreezeTTS-2` 既没 remote code，transformers 也没有 `breeze` 架构，所以单独写了 `breeze` 引擎
  （自动拉官方 `breeze-tts` 代码）；**没有 CUDA 时直接拒绝**（连权重都不下），要硬试得开 `allow_cpu`。
- `Fish Speech S2 Pro` 只用 `external` 引擎登记元数据：本应用不下载也不运行，
  点按钮只会给出官方跑法与限制（gated 权重 + 只支持 SGLang/NVIDIA）。
- `IndexTTS 2` 跑在自己的 venv 里，激活它之后共享环境的模型会**集体不可用**（依赖互斥，切回来即恢复）；
  它的 torch 2.8 / python 3.11 不会装进共享环境。
- `edge-tts` 带 `platforms = ["windows"]`：非 Windows 平台连模型列表里都不会出现。
- `hf` extras 会拉起 `torch`，首次安装体积较大（建议先 `just env-model edge-tts` 验证链路，它零权重）。
- 中文表格在等宽终端里可能对不齐（CJK 宽度问题），不影响功能。
- 主动取消下载还没有实现：中途关掉应用，下次「继续下载」会从 `.incomplete` 断点续传。
- 并行下载碰到镜像限流（429 / 连接重置）时，报错里会写清是哪个文件失败，把并发调小（清单里写
  `max_workers`，或设 `TTS_DOWNLOAD_WORKERS=1`）再点「继续下载」即可，已下完的文件不会重下。
- `YourTTS` 的权重是 CC BY-NC-ND 4.0，请勿商用。
- 桌面壳需要 Go 1.25+；首次 `just desktop` 会下载 NSGo 依赖（`purego` 等，几 MB）。
- 桌面壳的试听：Windows 走 MCI（winmm，wav / mp3 / flac 都能放），macOS `afplay`，Linux `paplay` / `aplay` / `ffplay`。
- 托盘只有 Windows 实现了（自己调 `Shell_NotifyIcon`，NSGo 没有托盘 API）；macOS / Linux 上关窗口就等于退出。
- 单实例用的是一个本地端口标记（不是锁文件）：被任务管理器强杀后端口立刻释放，不会留假锁。
- 在 WSL 里用 `VAR=x ./tts-server.exe` 启动 Windows 版可执行文件时，`VAR` **不会**传进 Windows 进程
  （WSL 不转发环境变量），所以 `UV_DEFAULT_INDEX` / `HF_ENDPOINT` 这类变量得在 Windows 侧
  `set` 之后启动，或者用 `cmd.exe /c "set VAR=x && ..."`。
