#!/usr/bin/env python3
"""清理构建产物与运行时数据（跨平台）。"""

from __future__ import annotations

import shutil
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

BUILD_TARGETS = ["bin"]
ALL_TARGETS = [
    "bin",
    "web/node_modules",
    "web/dist",
    "dist",
    ".runtime",
    "desktop/dist",
    ".tmp",
]


def main(argv: list[str]) -> int:
    """不带参数 = 全清；`build` = 只清编译产物（bin/）。"""
    targets = BUILD_TARGETS if argv[:1] == ["build"] else ALL_TARGETS
    for rel in targets:
        path = ROOT / rel
        if path.is_dir():
            shutil.rmtree(path, ignore_errors=True)
            print(f"[clean] 已删除 {rel}")
        elif path.exists():
            path.unlink()
            print(f"[clean] 已删除 {rel}")
    print("[clean] 完成")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
