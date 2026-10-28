#!/usr/bin/env python3
"""环境自检：打印 os / rust / node / python / 关键目录状态。"""

from __future__ import annotations

import os
import shutil
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


def run(cmd: list[str]) -> str:
    try:
        out = subprocess.run(cmd, capture_output=True, text=True, timeout=20)
    except Exception as exc:  # noqa: BLE001
        return f"未安装（{type(exc).__name__}）"
    if out.returncode != 0:
        first = (out.stderr or out.stdout).strip().splitlines()
        return f"不可用（{first[0] if first else out.returncode}）"
    return (out.stdout or out.stderr).strip().splitlines()[0]


def line(label: str, value: str) -> None:
    print(f"  {label:<12} {value}")


def main() -> int:
    print("TTS Manager 环境自检")
    print(f"  仓库         {ROOT}")
    line("os", f"{sys.platform} / python {sys.version.split()[0]}")
    line("rustc", run(["rustc", "-V"]))
    line("cargo", run(["cargo", "-V"]))
    line("node", run(["node", "-v"]))
    line("npm", run(["npm", "-v"]))
    line("python", run([sys.executable, "-V"]))
    line("uv", run(["uv", "--version"]))
    line("go", run(["go", "version"]))

    print("\n  可选工具")
    for tool in ("just", "git", "curl"):
        line(tool, shutil.which(tool) or "未找到")

    print("\n  目录")
    for rel in ("Cargo.toml", "justfile", "web/package.json", "web/node_modules",
                "web/dist", ".runtime", "config/models.toml", "desktop/go.mod"):
        path = ROOT / rel
        line(rel, "存在" if path.exists() else "缺失")

    env_home = os.environ.get("TTS_HOME")
    line("TTS_HOME", env_home or "（未设置，使用系统数据目录）")
    line("HF_ENDPOINT", os.environ.get("HF_ENDPOINT") or "（默认 huggingface.co）")
    print("\n  提示：缺少 python 环境时运行 `just env`；缺少前端依赖时运行 `just web-install`；")
    print("        桌面壳需要 Go 1.25+（`just desktop` 会自己拉 NSGo 依赖）。")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
