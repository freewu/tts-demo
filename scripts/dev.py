#!/usr/bin/env python3
"""一条命令拉起后端 + 前端（Windows / macOS / Linux 通用）。

    python scripts/dev.py [--port 8848] [--skip-web]

- 前端依赖缺失时自动 npm install；
- 等后端 /api/health 通过后再启动 Vite（避免前端 502）；
- Ctrl-C 或任一进程退出时，整棵进程树一起收掉。
"""

from __future__ import annotations

import argparse
import os
import shutil
import subprocess
import sys
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
WEB = ROOT / "web"


def which(name: str) -> str:
    path = shutil.which(name)
    if not path:
        raise SystemExit(
            f"[dev] 找不到 {name}，请先安装并确保它在 PATH 中可用。"
            "\n      提示：Rust 用 rustup 安装，Node 用 nvm/fnm/官方安装包。"
        )
    return path


def wait_health(url: str, timeout: float, proc: subprocess.Popen) -> bool:
    deadline = time.time() + timeout
    while time.time() < deadline:
        if proc.poll() is not None:
            raise SystemExit("[dev] 后端进程已退出，请检查上面的编译/启动日志")
        try:
            with urllib.request.urlopen(url, timeout=2) as resp:
                if resp.status == 200:
                    return True
        except Exception:
            time.sleep(0.4)
    return False


def terminate(proc: subprocess.Popen) -> None:
    if proc.poll() is not None:
        return
    if os.name == "nt":
        subprocess.run(
            ["taskkill", "/F", "/T", "/PID", str(proc.pid)],
            capture_output=True,
        )
        return
    proc.terminate()
    try:
        proc.wait(timeout=10)
    except subprocess.TimeoutExpired:
        proc.kill()


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="TTS Manager 开发模式")
    parser.add_argument(
        "--port", type=int, default=int(os.environ.get("TTS_PORT", "8848"))
    )
    parser.add_argument("--skip-web", action="store_true", help="只跑后端")
    args = parser.parse_args(argv)

    cargo = which("cargo")
    npm = which("npm")

    if not (WEB / "node_modules").exists():
        print("[dev] 首次运行，安装前端依赖（npm install）…", flush=True)
        subprocess.run(
            [npm, "install", "--no-fund", "--no-audit"], cwd=WEB, check=True
        )

    env = os.environ.copy()
    env["TTS_PORT"] = str(args.port)

    api = f"http://127.0.0.1:{args.port}"
    print(f"[dev] 启动后端 {api}（cargo run -p tts-server）", flush=True)
    procs: list[subprocess.Popen] = []
    server = subprocess.Popen(
        [cargo, "run", "-p", "tts-server", "--", "--port", str(args.port)],
        cwd=ROOT,
        env=env,
    )
    procs.append(server)

    try:
        if not wait_health(f"{api}/api/health", 600, server):
            print(f"[dev] 后端健康检查超时（{api}/api/health）", file=sys.stderr)
            return 1
        print(f"[dev] 后端就绪 {api}", flush=True)

        if args.skip_web:
            server.wait()
            return server.returncode or 0

        web_env = env.copy()
        web_env["TTS_API"] = api
        print("[dev] 启动前端 http://127.0.0.1:5273（Vite HMR）", flush=True)
        web = subprocess.Popen([npm, "run", "dev"], cwd=WEB, env=web_env)
        procs.append(web)

        while True:
            for proc in procs:
                if proc.poll() is not None:
                    return proc.returncode or 0
            time.sleep(0.5)
    except KeyboardInterrupt:
        print("\n[dev] 收到 Ctrl-C，正在退出…", flush=True)
        return 0
    finally:
        for proc in reversed(procs):
            terminate(proc)


if __name__ == "__main__":
    raise SystemExit(main())
