#!/usr/bin/env python3
"""在 desktop/ 里跑 Go 命令（run / build / check）。

为什么要这层包装：桌面壳是 Windows GUI 程序，用 NSGo 画原生窗口。
WSL 里的 `go` 是 Linux 版（只能编出 Linux 二进制，窗口根本不会出现，
而且 WSL 的 GOMODCACHE 里没有 nsgo，DNS 也常常不通），所以 WSL 下必须
换成 cmd.exe 里那套 Windows Go。Windows 与原生 Linux/macOS 直接透传。

用法：
    python scripts/desktop.py run      # 编译（含图标资源）并启动窗口
    python scripts/desktop.py build    # 产物写到 bin/
    python scripts/desktop.py check    # gofmt + vet + test
    python scripts/desktop.py vet|test|fmt
"""

from __future__ import annotations

import os
import platform
import shutil
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DESKTOP = ROOT / "desktop"
GO = os.environ.get("TTS_GO", "go")

sys.path.insert(0, str(Path(__file__).resolve().parent))

import goutil  # noqa: E402


def _wsl() -> bool:
    return goutil.wsl()


def _run(argv: list[str]) -> int:
    print("+ " + " ".join(argv), flush=True)
    return subprocess.call(argv, cwd=str(DESKTOP))


def _windows_path(path: Path) -> str:
    return goutil.windows_path(path)


def go(args: list[str]) -> int:
    """在 desktop/ 里跑 go。

    WSL 下转给 cmd.exe 里的 Windows Go（批处理 + 转义全部由 goutil 处理），
    其它平台直接透传 —— 以前这里自带一份，两处都得改，索性收敛到 goutil。
    """
    return goutil.go(args, cwd=DESKTOP)


def _gofmt() -> int:
    """gofmt -l . 必须为空。"""
    proc = goutil.capture(["gofmt", "-l", "."], cwd=DESKTOP)
    if proc.returncode != 0:
        sys.stderr.write(proc.stderr)
        return proc.returncode
    left = proc.stdout.strip()
    if left:
        print("gofmt 需要重新格式化（先跑 just desktop-fmt）：", file=sys.stderr)
        print(left, file=sys.stderr)
        return 1
    return 0


def exe_suffix() -> str:
    return ".exe" if (os.name == "nt" or _wsl()) else ""


def host_target() -> str:
    """nsgo.yaml 的 target 名：windows_x64 / macos_arm64 / linux_x64 …"""
    if os.name == "nt" or _wsl():
        return "windows_x64"
    machine = platform.machine().lower()
    arch = "arm64" if machine in ("arm64", "aarch64") else "x64"
    if sys.platform == "darwin":
        return f"macos_{arch}"
    return f"linux_{arch}"


def nsgo_build(dest: Path) -> int:
    """用 `go tool nsgo build` 出包，再把 exe 拷到 dest。

    为什么不直接 `go build`：图标（`nsgo.yaml` 的 `icon.png`）是 nsgo 临时写一个
    `nsgo_icon_windows_<arch>.syso` 到包里、让 go 链接进去的 —— 手工 `go build`
    出来的 exe 没有图标，资源管理器/任务栏/托盘全是白板。
    """
    target = host_target()
    if go(["tool", "nsgo", "build", "-target", target]) != 0:
        return 1
    built = newest_build(target)
    if built is None:
        print(f"[desktop] nsgo build 没产出 {target} 的产物（看上面的日志）", file=sys.stderr)
        return 1
    dest.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(built, dest)
    print(f"[desktop] 产物：{dest}（{dest.stat().st_size / 1e6:.1f} MB，图标已内嵌）")
    return 0


def newest_build(target: str) -> Path | None:
    """`desktop/dist/<name>-<version>-<target>/` 里刚编出来的可执行文件。"""
    candidates = [
        p
        for p in (DESKTOP / "dist").glob(f"*-{target}/*")
        if p.is_file() and p.stat().st_mode & 0o111 and (exe_suffix() == "" or p.suffix == ".exe")
    ]
    if not candidates:
        return None
    return max(candidates, key=lambda p: p.stat().st_mtime)


def server_binary() -> Path | None:
    """已编好的 tts-server（桌面壳自己拉起后端时用）。"""
    return goutil.find("tts-server")


def ensure_server() -> int:
    """桌面壳不会自己编译后端：缺了就补一次 `go build ./cmd/tts-server`。"""
    if server_binary() or os.environ.get("TTS_SERVER"):
        return 0
    print("[desktop] 还没有 tts-server，先编译后端（go build ./cmd/tts-server）", flush=True)
    return 0 if goutil.build("tts-server", "./cmd/tts-server") else 1


def cmd_run() -> int:
    """编译（走 nsgo，图标才对）再启动窗口。

    不用 `go run`：它会留一个中间可执行文件 + 子进程，Ctrl-C 收不干净，
    窗口崩了也看不出是谁崩的。先出包到 bin/ 再跑，路径好找、日志好贴。
    """
    if ensure_server() != 0:
        return 1
    exe = goutil.BIN / ("tts-manager-desktop-dev" + exe_suffix())
    exe.parent.mkdir(parents=True, exist_ok=True)
    if nsgo_build(exe) != 0:
        return 1
    print(f"[desktop] 启动 {exe}（后端要么已经在跑，要么由它自己拉起）", flush=True)
    if _wsl():
        return _run(["cmd.exe", "/c", _windows_path(exe)])
    return _run([str(exe)])


def cmd_build() -> int:
    return nsgo_build(goutil.BIN / ("tts-manager-desktop" + exe_suffix()))


def cmd_check() -> int:
    for step, fn in (
        ("gofmt", _gofmt),
        ("go vet", lambda: go(["vet", "./..."])),
        ("go test", lambda: go(["test", "./..."])),
    ):
        code = fn()
        if code != 0:
            print(f"[desktop] {step} 失败", file=sys.stderr)
            return code
    print("[desktop] gofmt / vet / test 全绿")
    return 0


COMMANDS = {
    "run": cmd_run,
    "build": cmd_build,
    "check": cmd_check,
    "vet": lambda: go(["vet", "./..."]),
    "test": lambda: go(["test", "./..."]),
    "fmt": lambda: go(["fmt", "./..."]),
}


def main(argv: list[str]) -> int:
    action = argv[1] if len(argv) > 1 else "run"
    if action in ("-h", "--help", "help"):
        print(__doc__.strip())
        return 0
    if action not in COMMANDS:
        sys.exit(f"未知动作 {action}，可选：{', '.join(sorted(COMMANDS))}")
    if not DESKTOP.is_dir():
        sys.exit(f"找不到 desktop/ 目录：{DESKTOP}")
    if _wsl():
        print("[desktop] WSL 环境：改用 cmd.exe 里的 Windows Go（Linux Go 编不出 GUI）", flush=True)
        if not shutil.which("cmd.exe"):
            sys.exit("WSL 里找不到 cmd.exe，无法调用 Windows Go")
    return COMMANDS[action]()


if __name__ == "__main__":
    sys.exit(main(sys.argv))
