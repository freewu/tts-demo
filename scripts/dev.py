#!/usr/bin/env python3
"""一条命令拉起后端 + 前端（Windows / macOS / Linux 通用）。

    python scripts/dev.py [--port 8848] [--skip-web] [--no-open]

- 前端依赖缺失时自动 npm install；
- 等后端 /api/health 通过后再启动 Vite（避免前端 502）；
- 前端起来后自动打开浏览器（--no-open / TTS_NO_OPEN=1 关掉）；
- Ctrl-C 或任一进程退出时，整棵进程树一起收掉。
"""

from __future__ import annotations

import argparse
import os
import shutil
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
WEB = ROOT / "web"
WEB_PORT = 5273  # 与 web/vite.config.ts 的 server.port 保持一致

sys.path.insert(0, str(Path(__file__).resolve().parent))

import goutil  # noqa: E402


def which(name: str) -> str:
    path = shutil.which(name)
    if not path:
        raise SystemExit(
            f"[dev] 找不到 {name}，请先安装并确保它在 PATH 中可用。"
            "\n      提示：Go 用官方安装包（1.25+），Node 用 nvm/fnm/官方安装包。"
        )
    return path


def open_browser(url: str) -> None:
    """把浏览器叫起来。

    WSL 里没有 xdg-open 也不该用（会把 Linux 浏览器开到虚拟屏幕外），
    统一走 Windows 侧的 `start`，才符合「GUI 要出现」的期待。
    """
    try:
        if os.name == "nt":
            os.startfile(url)  # type: ignore[attr-defined]
            return
        if shutil.which("cmd.exe"):
            subprocess.Popen(
                ["cmd.exe", "/c", "start", "", url],
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            return
        opener = shutil.which("xdg-open") or shutil.which("open")
        if opener:
            subprocess.Popen(
                [opener, url],
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
    except Exception as exc:  # 打不开浏览器不该影响服务
        print(f"[dev] 打开浏览器失败（不影响服务，手动访问 {url}）：{exc}", file=sys.stderr)


def loopback_dead(port: int) -> bool:
    """WSL 的 127.0.0.1 是否整体不通。

    dllhost.exe（WSL2 的 localhost 中继）被杀掉之后，WSL 里连自己的监听端口
    也会一直超时 —— 表现就是「后端起来了但 /api/health 永远不通」。
    """
    import socket

    sock = socket.socket()
    sock.settimeout(1.5)
    try:
        # 超时(EWOULDBLOCK/EAGAIN) 而不是「拒绝」= 中继死了
        return sock.connect_ex(("127.0.0.1", port)) in (11, 10060)
    finally:
        sock.close()


def wait_health(url: str, timeout: float, proc: subprocess.Popen, port: int) -> bool:
    started = time.time()
    deadline = started + timeout
    while time.time() < deadline:
        if proc.poll() is not None:
            raise SystemExit("[dev] 后端进程已退出，请检查上面的编译/启动日志")
        try:
            with urllib.request.urlopen(url, timeout=2) as resp:
                if resp.status == 200:
                    return True
        except Exception:
            if time.time() - started > 45 and loopback_dead(port):
                raise SystemExit(
                    f"[dev] {url} 一直不通，而且 WSL 里连 127.0.0.1:{port} 也超时。\n"
                    "      WSL 的 localhost 中继（dllhost.exe）多半被打死了 —— 常见原因是\n"
                    "      「端口被占用」时按 PID 直接 taskkill 到了 dllhost。\n"
                    "      修复：在 PowerShell 里执行 `wsl --shutdown`，重新打开 WSL 再跑。"
                )
            time.sleep(0.4)
    return False


def healthy(url: str) -> bool:
    try:
        with urllib.request.urlopen(url, timeout=2) as resp:
            return resp.status == 200
    except Exception:
        return False


def serving(host: str, port: int) -> bool:
    """端口上是否真的有人在服务。

    不能只看 TCP connect：WSL2 的 localhost 中继(dllhost)会把已死进程的端口留着，
    连得上但没有任何响应，于是「端口被占用」成了误报。这里要求对方回一个 HTTP 响应。
    """
    for path in ("/api/health", "/"):
        try:
            with urllib.request.urlopen(f"http://{host}:{port}{path}", timeout=1.5) as resp:
                return resp.status < 500
        except urllib.error.HTTPError:
            return True
        except Exception:
            continue
    return False


def complain_port_busy(port: int) -> None:
    print(f"[dev] 端口 {port} 已被占用，先关掉占用的进程再试：", file=sys.stderr)
    print(f"      Windows: netstat -ano | findstr {port}  →  taskkill /F /PID <PID>", file=sys.stderr)
    print(
        "      提示：上次在 WSL 里跑 dev 时，node 是 Windows 进程，WSL 的 kill 收不掉它，"
        "所以端口会一直占着。",
        file=sys.stderr,
    )
    print(
        "      ⚠ 如果那个 PID 是 dllhost.exe：那是 WSL 的 localhost 中继，"
        "杀掉会让 WSL 的 127.0.0.1 全部连不通（跟 Windows 互相都连不上），"
        "只能用 `wsl --shutdown`（PowerShell）重启 WSL 恢复。",
        file=sys.stderr,
    )


# 只有在 WSL 里能安全杀掉的 Windows 进程。node.exe 是 vite；
# dllhost.exe 绝对不行 —— 它是 WSL2 的 localhost 中继，杀了之后
# WSL 里所有 127.0.0.1 连接（包括连 Windows 的服务）都会超时，
# 只能 `wsl --shutdown` 才能恢复。
KILLABLE_IMAGES = {"node.exe", "npm.exe", "npx.exe"}


def windows_image_name(pid: str) -> str:
    """查 PID 对应的可执行文件名（小写）；查不到返回空串。"""
    try:
        out = subprocess.run(
            ["cmd.exe", "/c", f"tasklist /FI \"PID eq {pid}\" /FO CSV /NH"],
            capture_output=True,
            text=True,
            timeout=10,
        ).stdout
    except (OSError, subprocess.SubprocessError):
        return ""
    for line in out.splitlines():
        cells = line.strip().strip('"').split('","')
        if cells:
            return cells[0].strip('"').lower()
    return ""


def kill_windows_listener(port: int) -> bool:
    """在 WSL 里收掉监听 port 的 Windows 进程（vite 就是 node.exe）。

    WSL 的 kill 只能管到进程树的 WSL 侧，跨过去的 node.exe 会活下来占着端口，
    所以退出时按端口反查 PID 再 taskkill。**只杀白名单里的进程**：
    中继进程 dllhost.exe 也常常出现在这个端口上，误杀会把 WSL 的网络打断。
    返回是否真的动手了。
    """
    if os.name == "nt" or not shutil.which("cmd.exe"):
        return False
    try:
        out = subprocess.run(
            ["cmd.exe", "/c", f"netstat -ano | findstr LISTENING | findstr :{port}"],
            capture_output=True,
            text=True,
            timeout=10,
        ).stdout
    except (OSError, subprocess.SubprocessError):
        return False
    pids = {line.split()[-1] for line in out.splitlines() if line.strip()}
    killed = False
    for pid in sorted(pids):
        if not pid.isdigit():
            continue
        image = windows_image_name(pid)
        if image not in KILLABLE_IMAGES:
            print(
                f"[dev] 端口 {port} 上是 {image or '未知进程'}(PID {pid})，不是 vite，跳过不杀"
                "（dllhost.exe 是 WSL 的 localhost 中继，杀了会断网）",
                file=sys.stderr,
            )
            continue
        subprocess.run(
            ["cmd.exe", "/c", f"taskkill /F /PID {pid}"],
            capture_output=True,
            timeout=10,
        )
        killed = True
    return killed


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
    parser.add_argument(
        "--no-open",
        dest="open",
        action="store_false",
        default=os.environ.get("TTS_NO_OPEN", "") == "",
        help="前端起来后不自动打开浏览器",
    )
    args = parser.parse_args(argv)

    # SIGTERM（docker stop / 关终端）也走 Ctrl-C 那条清理路径
    def _term(_signum: int, _frame: object) -> None:
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, _term)

    npm = which("npm")

    if not (WEB / "node_modules").exists():
        print("[dev] 首次运行，安装前端依赖（npm install）…", flush=True)
        subprocess.run(
            [npm, "install", "--no-fund", "--no-audit"], cwd=WEB, check=True
        )

    if serving("127.0.0.1", args.port):
        complain_port_busy(args.port)
        return 1

    env = os.environ.copy()
    env["TTS_PORT"] = str(args.port)

    server_exe = goutil.ensure("tts-server", "./cmd/tts-server")
    if server_exe is None:
        print("[dev] 编译后端失败（看上面的 go build 输出）", file=sys.stderr)
        return 1

    api = f"http://127.0.0.1:{args.port}"
    print(f"[dev] 启动后端 {api}（{server_exe}）", flush=True)
    procs: list[subprocess.Popen] = []
    server = subprocess.Popen(
        [str(server_exe), "--port", str(args.port)],
        cwd=ROOT,
        env=env,
    )
    procs.append(server)

    try:
        if not wait_health(f"{api}/api/health", 600, server, args.port):
            print(f"[dev] 后端健康检查超时（{api}/api/health）", file=sys.stderr)
            return 1
        print(f"[dev] 后端就绪 {api}", flush=True)

        if args.skip_web:
            server.wait()
            return server.returncode or 0

        if serving("127.0.0.1", WEB_PORT):
            complain_port_busy(WEB_PORT)
            return 1

        web_env = env.copy()
        web_env["TTS_API"] = api
        print(f"[dev] 启动前端 http://127.0.0.1:{WEB_PORT}（Vite HMR）", flush=True)
        web = subprocess.Popen([npm, "run", "dev"], cwd=WEB, env=web_env)
        procs.append(web)

        # 端口真的开始服务了再开浏览器，否则会看到「无法访问」
        if args.open:
            deadline = time.time() + 30
            while time.time() < deadline and not serving("127.0.0.1", WEB_PORT):
                time.sleep(0.3)
            if serving("127.0.0.1", WEB_PORT):
                open_browser(f"http://127.0.0.1:{WEB_PORT}/")

        # 注意：WSL 里的 npm 是 Windows 的 shim，它可能把 vite 丢下就自己退出
        # （端口仍然在听），所以存活判断要结合端口，不能只看进程返回值。
        while True:
            if server.poll() is not None and not healthy(f"{api}/api/health"):
                print("[dev] 后端已退出", file=sys.stderr)
                return server.returncode or 0
            if web.poll() is not None and not serving("127.0.0.1", WEB_PORT):
                print("[dev] 前端已退出", file=sys.stderr)
                return web.returncode or 0
            time.sleep(0.5)
    except KeyboardInterrupt:
        print("\n[dev] 收到 Ctrl-C，正在退出…", flush=True)
        return 0
    finally:
        for proc in reversed(procs):
            terminate(proc)
        if serving("127.0.0.1", WEB_PORT):
            # WSL 场景下 vite 是 Windows 进程，按端口补一刀
            kill_windows_listener(WEB_PORT)
        if serving("127.0.0.1", WEB_PORT):
            print(
                f"[dev] 端口 {WEB_PORT} 还在监听（多半是 Windows 侧的 vite 残留进程）。",
                file=sys.stderr,
            )
            complain_port_busy(WEB_PORT)


if __name__ == "__main__":
    raise SystemExit(main())
