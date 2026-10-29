#!/usr/bin/env python3
"""跑 tts 命令行（Go 版）：缺了或源码更新过就先编译。

justfile 里不再直接写 go build —— Windows / WSL / Linux 来回切时，
编译参数和产物路径最容易出岔子，收敛到这里一处。
"""

from __future__ import annotations

import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import goutil  # noqa: E402

ROOT = goutil.ROOT


def main(argv: list[str]) -> int:
    exe = goutil.ensure("tts", "./cmd/tts")
    if exe is None:
        print("编译 tts 失败（看上面的 go build 输出）", file=sys.stderr)
        return 2
    return subprocess.call([str(exe), *argv])


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
