#!/usr/bin/env python3
"""Go 构建的公共小工具（WSL / Windows / Linux / macOS 通用）。

为什么要这层：WSL 里的 `go` 是 Linux 版，编出来的可执行文件点不出原生窗口，
也连不上 Windows 侧的 python venv。所以 WSL 下一律转调 cmd.exe 里的 Windows Go。
Windows 与原生 Linux/macOS 直接透传。

产物统一落在仓库根的 `bin/`：`bin/tts(.exe)`、`bin/tts-server(.exe)`。
"""

from __future__ import annotations

import itertools
import os
import shutil
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
BIN = ROOT / "bin"
GO = os.environ.get("TTS_GO", "go")


def wsl() -> bool:
    if os.name == "nt":
        return False
    try:
        return "microsoft" in Path("/proc/version").read_text(encoding="utf-8", errors="ignore").lower()
    except OSError:
        return False


def exe_suffix() -> str:
    """WSL 下产物也是给 Windows 跑的，所以同样是 .exe。"""
    return ".exe" if (os.name == "nt" or wsl()) else ""


def windows_path(path: Path) -> str:
    """把 WSL 路径翻成 Windows 路径（cmd.exe 只认后者）。"""
    try:
        out = subprocess.run(
            ["wslpath", "-w", str(path)], capture_output=True, text=True, timeout=10, check=True
        ).stdout.strip()
    except (OSError, subprocess.SubprocessError) as exc:
        sys.exit(f"wslpath 翻译路径失败：{exc}")
    if not out:
        sys.exit(f"wslpath 翻译路径为空：{path}")
    return out


def _cmd_quote(arg: str) -> str:
    return f'"{arg}"' if (" " in arg or "\t" in arg) else arg


_seq = itertools.count()


def _windows_run(cwd: Path, args: list[str], capture: bool = False) -> int | subprocess.CompletedProcess[str]:
    """通过 cmd.exe 跑一条命令（WSL 专用）。

    cmd.exe 只吃一条命令行字符串，`/c` 里再套引号会被吃掉几个，
    所以落一个临时 .cmd 批处理让 cmd 自己解析，省掉所有转义问题。

    文件名带 pid + 自增序号：`just check` 会连着跑好几条 go 命令，
    同名文件「删完立刻重建」时 Windows 侧的删除是延迟生效的，
    重建出来的脚本会被它顺手删掉，cmd.exe 就报「不是内部或外部命令」。
    """
    tmp_dir = ROOT / ".tmp"
    tmp_dir.mkdir(exist_ok=True)
    script = tmp_dir / f"go-run-{os.getpid()}-{next(_seq)}.cmd"
    body = "\r\n".join(
        ["@echo off", f"cd /d {windows_path(cwd)}"]
        + [args[0] + " " + " ".join(_cmd_quote(a) for a in args[1:]), ""]
    )
    script.write_text(body, encoding="utf-8")
    try:
        if capture:
            # 批处理里带 chcp 才能正确回传中文，否则按 cp936 解出来是乱码
            return subprocess.run(
                ["cmd.exe", "/c", windows_path(script)], capture_output=True, text=True, errors="replace"
            )
        print("+ " + " ".join(args), flush=True)
        return subprocess.call(["cmd.exe", "/c", windows_path(script)])
    finally:
        script.unlink(missing_ok=True)
        # 之前崩掉的进程可能留下同名族文件，超过一天的一并扫掉（失败无所谓）
        for stale in tmp_dir.glob("go-run-*.cmd"):
            if stale != script:
                try:
                    if time.time() - stale.stat().st_mtime > 86400:
                        stale.unlink(missing_ok=True)
                except OSError:
                    pass


def run(args: list[str], cwd: Path | None = None) -> int:
    """在 cwd（默认仓库根）里跑一条命令；WSL 下转给 cmd.exe。"""
    target = cwd or ROOT
    if wsl():
        return _windows_run(target, args)
    print("+ " + " ".join(args), flush=True)
    return subprocess.call(args, cwd=str(target))


def capture(args: list[str], cwd: Path | None = None) -> subprocess.CompletedProcess[str]:
    """跑一条命令并拿到输出（gofmt -l 这类要看输出的用）。"""
    target = cwd or ROOT
    if wsl():
        return _windows_run(target, args, capture=True)  # type: ignore[return-value]
    return subprocess.run(args, cwd=str(target), capture_output=True, text=True, errors="replace")


def go(args: list[str], cwd: Path | None = None) -> int:
    return run([GO, *args], cwd=cwd)


def binary(name: str) -> Path:
    return BIN / (name + exe_suffix())


def newest_source_mtime() -> float:
    """仓库里影响编译的源码的最新 mtime（用来判断产物是否过期）。"""
    newest = 0.0
    patterns = ("*.go", "internal/**/*.go", "cmd/**/*.go", "go.mod", "go.sum", "config/models.toml")
    for pattern in patterns:
        for path in ROOT.glob(pattern):
            if path.is_file():
                newest = max(newest, path.stat().st_mtime)
    return newest


def stale(name: str) -> bool:
    target = binary(name)
    if not target.is_file():
        return True
    return target.stat().st_mtime < newest_source_mtime()


def build(name: str, pkg: str, extra: list[str] | None = None) -> Path | None:
    """`go build -o bin/<name> <pkg>`，失败返回 None。

    输出路径传相对路径：WSL 下这条命令是交给 cmd.exe 跑的，
    绝对路径（/mnt/e/...）会被当成「当前盘符下的 /mnt/e/...」，产物就飞了。
    """
    BIN.mkdir(exist_ok=True)
    out = binary(name)
    rel = f"bin/{out.name}"
    if go(["build", *([] if extra is None else extra), "-o", rel, pkg]) != 0:
        return None
    return out


def ensure(name: str, pkg: str, extra: list[str] | None = None, rebuild: bool = False) -> Path | None:
    """需要时（缺失或源码更新）编译一次，返回可执行文件路径。"""
    if rebuild or stale(name):
        print(f"[go] 编译 {name} ← {pkg}", flush=True)
        return build(name, pkg, extra)
    return binary(name)


def find(name: str) -> Path | None:
    """先看 bin/，再看可执行文件旁边（打包后两者同级）。"""
    for candidate in (binary(name), ROOT / (name + exe_suffix()), shutil.which(name)):
        if candidate and Path(candidate).is_file():
            return Path(candidate)
    return None
