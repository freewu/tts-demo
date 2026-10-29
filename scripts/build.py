#!/usr/bin/env python3
"""后端（Go）构建 / 格式化 / 静态检查 / 测试。

    python scripts/build.py            # 编 bin/tts-server 与 bin/tts
    python scripts/build.py --skip-web # 只编后端，不碰前端
    python scripts/build.py fmt        # gofmt -w .
    python scripts/build.py lint       # gofmt -l 必须为空 + go vet
    python scripts/build.py test       # go test ./...

WSL 下会自动转调 cmd.exe 里的 Windows Go（见 scripts/goutil.py）。
"""

from __future__ import annotations

import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import goutil  # noqa: E402

ROOT = goutil.ROOT
WEB = ROOT / "web"
PACKAGES = (("tts-server", "./cmd/tts-server"), ("tts", "./cmd/tts"))


def web_build() -> int:
    """后端会直接托管 web/dist，所以打包前先编前端。"""
    if not (WEB / "node_modules").exists():
        print("[build] 缺少 web/node_modules，先 npm install", file=sys.stderr)
        return 1
    npm = "npm.cmd" if sys.platform == "win32" else "npm"
    return subprocess.call([npm, "run", "build"], cwd=str(WEB))


def build(skip_web: bool) -> int:
    if not skip_web:
        code = web_build()
        if code != 0:
            print("[build] 前端构建失败", file=sys.stderr)
            return code
    for name, pkg in PACKAGES:
        if goutil.build(name, pkg) is None:
            return 1
        print(f"[build] {goutil.binary(name)}")
    return 0


def fmt() -> int:
    return goutil.go(["fmt", "./..."])


def lint() -> int:
    # gofmt -l 必须为空：残留未格式化的文件会让 CI/评审反复返工
    proc = goutil.capture(["gofmt", "-l", "."])
    if proc.returncode != 0:
        sys.stderr.write(proc.stderr)
        return proc.returncode
    left = "\n".join(
        line
        for line in proc.stdout.splitlines()
        if line.strip() and not line.startswith(("wsl:", "\ufeff", " ", "Microsoft"))
        and "\x00" not in line
        and line.strip().endswith(".go")
    )
    if left:
        print("gofmt 需要重新格式化（先跑 `just fmt`）：", file=sys.stderr)
        print(left, file=sys.stderr)
        return 1
    return goutil.go(["vet", "./..."])


def test() -> int:
    return goutil.go(["test", "./..."])


COMMANDS = {"fmt": fmt, "lint": lint, "test": test}


def main(argv: list[str]) -> int:
    action = argv[0] if argv and not argv[0].startswith("-") else ""
    if action in COMMANDS:
        return COMMANDS[action]()
    skip_web = "--skip-web" in argv
    unknown = [a for a in argv if a not in ("--skip-web",)]
    if unknown:
        print(f"[build] 未知参数：{' '.join(unknown)}", file=sys.stderr)
        return 2
    return build(skip_web)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
