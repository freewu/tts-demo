"""JSONL 协议编解码。

stdout 是协议通道，任何第三方库的 print 都不能污染它：
进程启动时把 sys.stdout 重定向到 stderr，协议输出走保存下来的原始 fd。
"""

from __future__ import annotations

import json
import sys
import threading
import time
from typing import Any, Dict, Optional

_real_stdout = sys.stdout
_lock = threading.Lock()


def install_stdout_guard() -> None:
    """把 sys.stdout 指向 stderr，保护协议通道。"""
    sys.stdout = sys.stderr


def _emit(payload: Dict[str, Any]) -> None:
    payload.setdefault("ts", int(time.time() * 1000))
    line = json.dumps(payload, ensure_ascii=False, default=str)
    with _lock:
        _real_stdout.write(line + "\n")
        _real_stdout.flush()


def log(message: str, level: str = "info") -> None:
    _emit({"type": "log", "level": level, "message": message})


def progress(
    stage: str, percent: Optional[float] = None, message: str = "", **extra: Any
) -> None:
    """上报进度。

    `extra` 用来带结构化细节（下载时是 bytes / total_bytes / files_done /
    files_total / file），Go 服务端会原样转成 SSE 事件，UI 就能画进度条。
    """
    payload: Dict[str, Any] = {
        "type": "progress",
        "stage": stage,
        "percent": percent,
        "message": message,
    }
    for key, value in extra.items():
        if value is not None:
            payload[key] = value
    _emit(payload)


def result(req_id: Optional[str], **data: Any) -> None:
    payload = {"id": req_id, "type": "result", "ok": True}
    payload.update(data)
    _emit(payload)


def error(req_id: Optional[str], message: str, **data: Any) -> None:
    payload = {"id": req_id, "type": "error", "ok": False, "message": message}
    payload.update(data)
    _emit(payload)


def emit_raw(payload: Dict[str, Any]) -> None:
    _emit(payload)


def read_requests(stream) -> Any:
    """逐行读取请求，返回 dict 迭代器。"""
    for line in stream:
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except json.JSONDecodeError as exc:  # 协议错误不应中断服务
            log(f"无法解析请求：{exc} <- {line[:200]}", level="warn")
            continue
        if isinstance(req, dict):
            yield req
