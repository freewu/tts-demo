# TTS Manager —— Go 后端 + NSGo(Go) 原生桌面 + React Web + 内置 Python 环境
#
# 跨平台：Windows 用 cmd，其余用 bash（不依赖 cygpath / Git Bash）。
# 需要脚本逻辑的配方都收敛到 scripts/*.py，Windows 下无额外依赖。
#
# 这里只留「用户视角」的命令：编译后端 / 跑桌面 / 跑前端 / 管理模型。
# go build 的具体参数都藏进 scripts/goutil.py、scripts/cli.py 与 scripts/desktop.py，
# 免得 Windows / WSL / Linux 三套 shell 各写一份。产物统一落在 bin/。
#
#   just --list      查看全部命令
#   just doctor      环境自检

set shell := ["bash", "-uc"]
set windows-shell := ["cmd", "/c"]
set dotenv-load := true

WEB := "web"
PYDIR := "python"
PORT := env("TTS_PORT", "8848")
API := "http://127.0.0.1:" + PORT
PY := env("TTS_PY", if os() == "windows" { "python" } else { "python3" })

# 所有模型 / 环境 / python 版本命令都走这个入口（自动找已编好的 tts）
CLI := "{{PY}} scripts/cli.py"

# ---------------------------------------------------------------- 默认

# 列出所有命令
default:
    @just --list --unsorted

# 环境自检（后端 / node / python / 目录状态）
doctor:
    {{PY}} scripts/doctor.py

# ---------------------------------------------------------------- 依赖

# 装前端依赖（Go 无需手动装依赖，首次 build 会自己拉）
setup: web-install

# 安装前端依赖
web-install:
    cd {{WEB}} && npm install --no-fund --no-audit

# 重装前端依赖（Windows / WSL 来回切换后必做：rollup 等原生包与平台绑定）
web-reinstall:
    {{PY}} -c "import shutil;shutil.rmtree('{{WEB}}/node_modules',ignore_errors=True)"
    cd {{WEB}} && npm install --no-fund --no-audit

# 创建 python venv 并安装 worker（含全部模型依赖，第一次会比较久）
env:
    {{CLI}} env --setup

# 只为某个模型安装依赖，例如 just env-model kokoro-82m
env-model model:
    {{CLI}} env --setup --model {{model}}

# ---------------------------------------------------------------- 开发

# 一条命令跑起后端 + Vite 前端（Ctrl-C 一起退出）
dev *ARGS:
    {{PY}} scripts/dev.py --port {{PORT}} {{ARGS}}

# 只跑后端（会托管 web/dist 与内置占位页）
server *ARGS:
    {{CLI}} serve --port {{PORT}} {{ARGS}}

# 只跑前端（Vite 代理到 TTS_PORT）
web-dev:
    cd {{WEB}} && npm run dev

# 构建前端到 web/dist（后端会直接托管）
web-build:
    cd {{WEB}} && npm run build

# NSGo 原生桌面壳（Go）：装好前端、必要时补编后端，再开窗口
desktop: web-build
    {{PY}} scripts/desktop.py run

# 打包桌面壳到 bin/（自带后端探测，可用 TTS_SERVER 指定）
desktop-build: build
    {{PY}} scripts/desktop.py build

# 桌面壳静态检查 + UI 测试（nsgotest 无头跑真实布局）
desktop-check:
    {{PY}} scripts/desktop.py check

# 只格式化桌面壳代码
desktop-fmt:
    {{PY}} scripts/desktop.py fmt

# ---------------------------------------------------------------- 模型

# 列出模型（含权重状态与下载进度）
list *ARGS:
    {{CLI}} list {{ARGS}}

# 准备模型：装依赖 + 下载权重（也就是「下载」按钮做的事）
prepare model:
    {{CLI}} prepare {{model}}

# 启用模型（可以同时启用多个）
activate model:
    {{CLI}} activate {{model}}

# 禁用模型（不填则全部禁用）
deactivate model="":
    {{CLI}} deactivate {{model}}

# 合成一句话：just say "你好" kokoro-82m zf_xiaoxiao 1.0
# model 不填就用「当前启用的」那个模型
say text model="" voice="" speed="1.0" out="out.wav":
    {{CLI}} say "{{text}}" {{ if model != "" { "--model " + model } else { "" } }} {{ if voice != "" { "--voice " + voice } else { "" } }} --speed {{speed}} -o {{out}}

# 生成记录：just history  /  just history --delete out.wav
history *ARGS:
    {{CLI}} history {{ARGS}}

# 查看 / 修改权重目录与产物目录
settings *ARGS:
    {{CLI}} settings {{ARGS}}

# CLI 透传：just tts list --refresh
tts *ARGS:
    {{CLI}} {{ARGS}}

# 打印运行时信息（数据目录、venv、模型缓存等）
info:
    {{CLI}} info

# 探测 HuggingFace 仓库结构（用 HF_ENDPOINT 可换镜像）
probe repo="BreezeBlue/Breeze-TTS-2":
    {{PY}} -c "import json,sys,urllib.request;print(json.dumps(json.load(urllib.request.urlopen(sys.argv[1])),indent=2,ensure_ascii=False))" "{{API}}/api/hub/{{repo}}?refresh=true"

# 从 logo.png 生成各端图标（desktop/assets/Icon.png + web/public/*）
icon:
    {{PY}} scripts/make_icon.py

# ---------------------------------------------------------------- python 版本

# 列出解释器（系统 / uv / 应用内置）与当前选择
python-list *ARGS:
    {{CLI}} python list {{ARGS}}

# 查询可下载的 CPython 版本（python-build-standalone）
python-versions:
    {{CLI}} python versions

# 下载并安装应用内置版本：just python-install 3.12
python-install version:
    {{CLI}} python install {{version}}

# 删除应用内置版本
python-remove version:
    {{CLI}} python remove {{version}}

# 选用某个解释器：just python-use "C:\...\python.exe"
python-use path:
    {{CLI}} python use "{{path}}"

# 回到"自动探测系统 python"
python-use-system:
    {{CLI}} python use --system

# 用当前基础解释器重建 venv 并重装依赖
python-recreate model="":
    {{CLI}} python recreate {{if model == "" { "" } else { "--model " + model }}}

# ---------------------------------------------------------------- 后端（Go）

# 编译后端（bin/tts-server 与 bin/tts）+ 前端
build: web-build
    {{PY}} scripts/build.py

# 只编后端，不碰前端
build-go:
    {{PY}} scripts/build.py --skip-web

# 格式化后端
fmt:
    {{PY}} scripts/build.py fmt

# 后端静态检查
lint:
    {{PY}} scripts/build.py lint

# 后端测试
test:
    {{PY}} scripts/build.py test

# python worker 测试（进度聚合 / 音频工具）
py-test:
    cd {{PYDIR}} && {{PY}} -m unittest discover -s tests

# 前端类型检查
web-check:
    cd {{WEB}} && npm run check

# 全量检查：后端 + python + 前端 + 桌面壳
check: fmt lint test py-test web-check desktop-check

# ---------------------------------------------------------------- 发布

# 打包到 dist/（含桌面壳）
package: build desktop-build
    {{PY}} scripts/package.py

# ---------------------------------------------------------------- 清理

# 清后端产物
clean:
    {{PY}} scripts/clean.py build

# 全清（含 node_modules / web/dist / dist / .runtime）
clean-all:
    {{PY}} scripts/clean.py
