#!/usr/bin/env python3
"""清理构建产物与运行时数据（跨平台）。"""

from __future__ import annotations

import shutil
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

TARGETS = [
    "target",
    "crates/tts-desktop/target",
    "web/node_modules",
    "web/dist",
    "dist",
    ".runtime",
]


def main() -> int:
    for rel in TARGETS:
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
    raise SystemExit(main())
