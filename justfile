# TTS Manager —— Rust(axum) 后端 + NSGo(Go) 原生桌面 + React Web + 内置 Python 环境
#
# 跨平台：Windows 用 cmd，其余用 bash（不依赖 cygpath / Git Bash）。
# 需要 bash 逻辑的配方都收敛到 scripts/*.py，Windows 下无额外依赖。
#
#   just --list      查看全部命令
#   just doctor      环境自检

set shell := ["bash", "-uc"]
set windows-shell := ["cmd", "/c"]
set dotenv-load := true

WEB := "web"
PORT := env("TTS_PORT", "8848")
API := "http://127.0.0.1:" + PORT
PY := env("TTS_PY", if os() == "windows" { "python" } else { "python3" })
GO := env("TTS_GO", "go")
DESKTOP_BIN := if os() == "windows" { "tts-manager-desktop.exe" } else { "tts-manager-desktop" }
DESKTOP_LDFLAGS := if os() == "windows" { "-s -w -H=windowsgui" } else { "-s -w" }

# ---------------------------------------------------------------- 默认

# 列出所有命令
default:
    @just --list --unsorted

# 环境自检（rust / node / python / 目录状态）
doctor:
    {{PY}} scripts/doctor.py

# ---------------------------------------------------------------- 依赖

# 安装 Rust 组件 + 前端依赖（幂等）
setup: web-install
    rustup component add rustfmt clippy

# 安装前端依赖
web-install:
    cd {{WEB}} && npm install --no-fund --no-audit

# 重装前端依赖（Windows / WSL 来回切换后必做：rollup 等原生包与平台绑定）
web-reinstall:
    {{PY}} -c "import shutil;shutil.rmtree('{{WEB}}/node_modules',ignore_errors=True)"
    cd {{WEB}} && npm install --no-fund --no-audit

# 创建 python venv 并安装 worker（含全部模型依赖，第一次会比较久）
env:
    cargo run -p tts-cli -- env --setup

# 只为某个模型安装依赖，例如 just env-model mock
env-model model:
    cargo run -p tts-cli -- env --setup --model {{model}}

# ---------------------------------------------------------------- 开发

# 一条命令跑起后端 + Vite 前端（Ctrl-C 一起退出）
dev *ARGS:
    {{PY}} scripts/dev.py --port {{PORT}} {{ARGS}}

# 只跑后端（会托管 web/dist 与内置占位页）
server *ARGS:
    cargo run -p tts-server -- --port {{PORT}} {{ARGS}}

# 只跑前端（Vite 代理到 TTS_PORT）
web-dev:
    cd {{WEB}} && npm run dev

# 构建前端到 web/dist（后端会直接托管）
web-build:
    cd {{WEB}} && npm run build

# NSGo 原生桌面壳（Go）：先构建后端，再开窗口
desktop: build
    cd desktop && {{GO}} run .

# 打包桌面壳到 target/（自带后端探测，可用 TTS_SERVER 指定）
desktop-build: build
    cd desktop && {{GO}} build -trimpath -ldflags "{{DESKTOP_LDFLAGS}}" -o ../target/{{DESKTOP_BIN}} .

# 桌面壳静态检查 + UI 测试（nsgotest 无头跑真实布局）
desktop-check:
    cd desktop && {{GO}} vet ./... && {{GO}} test ./...

# ---------------------------------------------------------------- 模型

# 列出模型
list *ARGS:
    cargo run -p tts-cli -- list {{ARGS}}

# 准备模型：装依赖 + 下载权重（重点：breeze-tts-2）
prepare model:
    cargo run -p tts-cli -- prepare {{model}}

# 切换（激活）模型
activate model:
    cargo run -p tts-cli -- activate {{model}}

# 释放模型（不填则释放全部）
deactivate model="":
    cargo run -p tts-cli -- deactivate {{model}}

# 合成一句话：just say "你好" mock formant 1.0
say text model="mock" voice="formant" speed="1.0" out="out.wav":
    cargo run -p tts-cli -- say "{{text}}" --model {{model}} --voice {{voice}} --speed {{speed}} -o {{out}}

# CLI 透传：just tts list --refresh
tts *ARGS:
    cargo run -p tts-cli -- {{ARGS}}

# 探测 HuggingFace 仓库结构（用 HF_ENDPOINT 可换镜像）
probe repo="BreezeBlue/Breeze-TTS-2":
    {{PY}} -c "import json,sys,urllib.request;print(json.dumps(json.load(urllib.request.urlopen(sys.argv[1])),indent=2,ensure_ascii=False))" "{{API}}/api/hub/{{repo}}?refresh=true"

# 从 logo.png 生成各端图标（desktop/assets/Icon.png + web/public/*）
icon:
    {{PY}} scripts/make_icon.py

# ---------------------------------------------------------------- python 版本

# 列出解释器（系统 / uv / 应用内置）与当前选择
python-list *ARGS:
    cargo run -p tts-cli -- python list {{ARGS}}

# 查询可下载的 CPython 版本（python-build-standalone）
python-versions:
    cargo run -p tts-cli -- python versions

# 下载并安装应用内置版本：just python-install 3.12
python-install version:
    cargo run -p tts-cli -- python install {{version}}

# 删除应用内置版本
python-remove version:
    cargo run -p tts-cli -- python remove {{version}}

# 选用某个解释器：just python-use "C:\...\python.exe"
python-use path:
    cargo run -p tts-cli -- python use "{{path}}"

# 回到"自动探测系统 python"
python-use-system:
    cargo run -p tts-cli -- python use --system

# 用当前基础解释器重建 venv 并重装依赖
python-recreate model="":
    cargo run -p tts-cli -- python recreate {{if model == "" { "" } else { "--model " + model }}}

# ---------------------------------------------------------------- 质量

# 格式化 Rust
fmt:
    cargo fmt --all

# 静态检查
lint:
    cargo clippy --workspace --all-targets -- -D warnings

# 跑测试
test:
    cargo test --workspace

# 前端类型检查
web-check:
    cd {{WEB}} && npx tsc --noEmit

# 全量检查
check: fmt web-check test desktop-check
    cargo clippy --workspace --all-targets -- -D warnings

# ---------------------------------------------------------------- 发布

# 构建 release（server + cli，内置 python 源码）
build: web-build
    cargo build --release --workspace

# 打包到 dist/（含桌面壳）
package: build desktop-build
    {{PY}} scripts/package.py

# ---------------------------------------------------------------- 清理

# 清 Rust 产物
clean:
    cargo clean

# 全清（含 node_modules / web/dist / dist / .runtime）
clean-all:
    {{PY}} scripts/clean.py

# 打印运行时信息（数据目录、venv、模型缓存等）
info:
    cargo run -p tts-cli -- info
