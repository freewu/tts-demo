#!/usr/bin/env python3
"""把 release 产物打包到 dist/（跨平台，替代原来的 bash shebang 配方）。"""

from __future__ import annotations

import os
import shutil
import sys
import tarfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DIST = ROOT / "dist"


def main() -> int:
    exe = ".exe" if os.name == "nt" else ""
    release = ROOT / "target" / "release"

    missing = [n for n in ("tts", "tts-server") if not (release / f"{n}{exe}").exists()]
    if missing:
        print(f"[package] 缺少 {', '.join(missing)}，请先运行 `just build`", file=sys.stderr)
        return 1

    DIST.mkdir(exist_ok=True)
    for name in ("tts", "tts-server"):
        shutil.copy2(release / f"{name}{exe}", DIST / f"{name}{exe}")

    web_dist = ROOT / "web" / "dist"
    if web_dist.exists():
        shutil.copytree(web_dist, DIST / "web", dirs_exist_ok=True)
    else:
        print("[package] 未找到 web/dist（先运行 `just web-build`）", file=sys.stderr)

    # 桌面壳是独立构建的（go build，见 justfile desktop-build），有就一起带上。
    # 桌面壳是 scripts/desktop.py build 的产物，落在 target/ 有就一起带上
    desktop = next(
        (
            p
            for p in (
                ROOT / "target" / f"tts-manager-desktop{exe}",
                release / f"tts-manager-desktop{exe}",
            )
            if p.exists()
        ),
        ROOT / "target" / f"tts-manager-desktop{exe}",
    )
    if desktop.exists():
        shutil.copy2(desktop, DIST / f"tts-manager-desktop{exe}")
    else:
        print("[package] 未找到 tts-manager-desktop（先运行 `just desktop-build`）", file=sys.stderr)

    shutil.copy2(ROOT / "config" / "models.toml", DIST / "models.toml")
    for extra in ("README.md", ".env.example"):
        src = ROOT / extra
        if src.exists():
            shutil.copy2(src, DIST / extra)

    archive = DIST / f"tts-manager-{time.strftime('%Y%m%d')}.tar.gz"
    with tarfile.open(archive, "w:gz") as tar:
        for path in sorted(DIST.iterdir()):
            if path == archive:
                continue
            tar.add(path, arcname=path.name)

    print(f"[package] 完成：{archive} ({archive.stat().st_size / 1024 / 1024:.1f} MB)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
