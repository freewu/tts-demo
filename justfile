# vim: set ft=make :
#
# TTS Manager —— Rust(gpui) + React + 内置 Python 环境
# 所有常用入口都收在这里：just --list 查看。

set shell := ["bash", "-uc"]
set dotenv-load := true

WEB_DIR := "web"
SERVER_PORT := env("TTS_PORT", "8848")
API := "http://127.0.0.1:" + SERVER_PORT
DESKTOP_MANIFEST := "crates/tts-desktop/Cargo.toml"

# ---------------------------------------------------------------- 默认

# 列出所有命令
default:
    @just --list --unsorted

# ---------------------------------------------------------------- 依赖

# 安装 Rust 组件 / 前端依赖（幂等）
setup: web-install
    rustup component add rustfmt clippy

# 安装前端依赖
web-install:
    cd {{WEB_DIR}} && npm install --no-fund --no-audit

# 创建 python venv 并安装 worker（含全部模型依赖，第一次会比较久）
env:
    cargo run -p tts-cli -- env --setup

# 只为某个模型安装依赖，例如 just env-model mock
env-model model:
    cargo run -p tts-cli -- env --setup --model {{model}}

# ---------------------------------------------------------------- 开发

# 一条命令跑起后端 + Vite 前端（Ctrl-C 一起退出）
dev:
    #!/usr/bin/env bash
    set -euo pipefail
    cargo build -p tts-server
    TTS_PORT={{SERVER_PORT}} ./target/debug/tts-server --port {{SERVER_PORT}} &
    SERVER_PID=$!
    trap 'kill $SERVER_PID 2>/dev/null || true' EXIT INT TERM
    cd {{WEB_DIR}} && TTS_API={{API}} npm run dev

# 只跑后端（会托管 web/dist 与内置占位页）
server *ARGS:
    cargo run -p tts-server -- --port {{SERVER_PORT}} {{ARGS}}

# 只跑前端（自动代理到 {{API}}）
web-dev:
    cd {{WEB_DIR}} && TTS_API={{API}} npm run dev

# 构建前端到 web/dist（后端会直接托管）
web-build:
    cd {{WEB_DIR}} && npm run build

# gpui 桌面壳（首次会编译 zed 的 gpui，比较慢）
desktop *ARGS:
    cargo run --manifest-path {{DESKTOP_MANIFEST}} --features gpui -- {{ARGS}}

# 桌面壳 + 前端构建产物
desktop-build: web-build
    cargo build --release --manifest-path {{DESKTOP_MANIFEST}} --features gpui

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

# 释放模型
deactivate model="":
    cargo run -p tts-cli -- deactivate {{model}}

# 合成一句话：just say "你好" mock formant 1.0
say text model="mock" voice="formant" speed="1.0" out="out.wav":
    cargo run -p tts-cli -- say "{{text}}" --model {{model}} --voice {{voice}} --speed {{speed}} -o {{out}}

# CLI 透传：just tts list --refresh
tts *ARGS:
    cargo run -p tts-cli -- {{ARGS}}

# 探测 HuggingFace 仓库结构（默认 https://huggingface.co，可用 HF_ENDPOINT 换镜像）
probe repo="BreezeBlue/Breeze-TTS-2":
    @curl -s "{{API}}/api/hub/{{repo}}?refresh=true" | python3 -m json.tool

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
    cd {{WEB_DIR}} && npx tsc --noEmit

# 全量检查
check: fmt web-check
    cargo test --workspace
    cargo clippy --workspace --all-targets -- -D warnings

# ---------------------------------------------------------------- 发布

# 构建 release（server + cli，内置 python 源码，可单文件分发）
build: web-build
    cargo build --release --workspace

# 打包到 dist/
package: build
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p dist
    cp target/release/tts target/release/tts-server dist/
    cp -r web/dist dist/web
    cp config/models.toml dist/models.toml
    tar -czf dist/tts-manager-$(date +%Y%m%d).tar.gz -C dist tts tts-server web models.toml
    ls -lh dist

# ---------------------------------------------------------------- 清理

# 清 Rust 产物
clean:
    cargo clean

# 全清（含 node_modules / 运行时数据）
clean-all:
    rm -rf target crates/tts-desktop/target {{WEB_DIR}}/node_modules {{WEB_DIR}}/dist
    rm -rf .runtime

# 打印运行时信息（数据目录、venv、模型缓存等）
info:
    cargo run -p tts-cli -- info
