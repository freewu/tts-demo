#!/usr/bin/env python3
"""跑 tts-cli：优先用已经编好的二进制，没有才退回 `cargo run`。

justfile 里不再直接写 cargo —— Windows / WSL / Linux 来回切时，
`cargo run` 的参数和产物路径最容易出岔子，收敛到这里一处。
"""

from __future__ import annotations

import os
import shutil
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
EXE = ".exe" if os.name == "nt" else ""


def binary() -> Path | None:
    """找现成的 tts-cli 可执行文件：debug / release 里取更新的那个。

    只按 release 优先会踩坑：改了代码只 `cargo build`（debug）之后，
    这里仍然拿旧的 release 产物跑，看起来像改动没生效。
    """
    found = [
        candidate
        for candidate in (ROOT / "target" / p / ("tts" + EXE) for p in ("release", "debug"))
        if candidate.is_file()
    ]
    if not found:
        return None
    return max(found, key=lambda c: c.stat().st_mtime)


def cargo() -> str | None:
    found = os.environ.get("CARGO") or shutil.which("cargo")
    if found:
        return found
    # rustup 装好的 cargo 不一定在 PATH 里（WSL 里尤其）
    fallback = Path.home() / ".cargo" / "bin" / ("cargo" + EXE)
    return str(fallback) if fallback.is_file() else None


def main(argv: list[str]) -> int:
    if not (ROOT / "Cargo.toml").is_file():
        print(f"找不到 Cargo.toml（{ROOT}）", file=sys.stderr)
        return 2

    line = [str(binary()), *argv] if binary() else None
    if line is None:
        exe = cargo()
        if exe is None:
            print("没有可用的 tts 二进制，也没找到 cargo：先 `just build`", file=sys.stderr)
            return 2
        line = [exe, "run", "-q", "-p", "tts-cli", "--", *argv]

    if os.name == "nt":
        return subprocess.call(line, cwd=ROOT)
    return subprocess.call(line, cwd=ROOT)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
