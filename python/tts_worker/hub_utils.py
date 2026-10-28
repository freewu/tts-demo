"""HuggingFace Hub 访问辅助（探测仓库结构 / 下载快照）。

显式支持 `HF_ENDPOINT`，方便用 hf-mirror.com 之类的镜像。

下载时会逐文件上报结构化进度（字节数 + 文件数），Rust 侧汇总成
`/api/models` 里的 `weights` 字段，UI 据此画进度条；进度只在内存里，
真正的续传靠 huggingface_hub 自己的 `.incomplete` 文件。
"""

from __future__ import annotations

import fnmatch
import json
import os
import threading
import time
import urllib.error
import urllib.request
from typing import Any, Dict, List, Optional, Tuple

from . import protocol

DEFAULT_IGNORE = [
    "*.md",
    "*.png",
    "*.jpg",
    "*.jpeg",
    "*.gif",
    "*.gitattributes",
    ".gitattributes",
]


def hf_endpoint() -> str:
    return os.environ.get("HF_ENDPOINT", "https://huggingface.co").rstrip("/")


def repo_info(repo: str, timeout: int = 20) -> Optional[Dict[str, Any]]:
    """GET /api/models/{repo}，失败返回 None（不抛异常）。"""
    if not repo:
        return None
    url = f"{hf_endpoint()}/api/models/{repo}?blobs=true"
    req = urllib.request.Request(url, headers={"User-Agent": "tts-manager/0.1"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return json.loads(resp.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        protocol.log(f"Hub 探测 {repo} 返回 HTTP {exc.code}", level="warn")
    except Exception as exc:  # 网络不可达
        protocol.log(f"Hub 探测 {repo} 失败: {exc}", level="warn")
    return None


def list_files(repo: str) -> List[str]:
    info = repo_info(repo) or {}
    siblings = info.get("siblings") or []
    return [s.get("rfilename", "") for s in siblings if s.get("rfilename")]


def has_pattern(files: List[str], pattern: str) -> bool:
    return any(pattern in f for f in files)


def plan_files(repo: str, options: Optional[Dict[str, Any]] = None) -> List[Tuple[str, int]]:
    """按下载参数挑出要下载的文件并带上大小（拿不到大小就记 0）。"""
    options = options or {}
    ignore = options.get("ignore_patterns") or DEFAULT_IGNORE
    allow = options.get("allow_patterns")
    info = repo_info(repo) or {}
    siblings = info.get("siblings") or []
    out: List[Tuple[str, int]] = []
    for sib in siblings:
        name = sib.get("rfilename") or sib.get("path") or ""
        if not name:
            continue
        if any(fnmatch.fnmatch(name, pat) for pat in ignore):
            continue
        if allow and not any(fnmatch.fnmatch(name, pat) for pat in allow):
            continue
        size = sib.get("size")
        out.append((name, int(size) if isinstance(size, int) else 0))
    return out


def human_bytes(n: float) -> str:
    units = ["B", "KiB", "MiB", "GiB", "TiB"]
    value, idx = float(n or 0), 0
    while value >= 1024 and idx < len(units) - 1:
        value /= 1024
        idx += 1
    if idx == 0:
        return f"{int(value)} {units[idx]}"
    return f"{value:.1f} {units[idx]}"


class _Progress:
    """把多个文件的 tqdm 进度聚合成一条「总进度」，并节流上报。"""

    def __init__(self, total_bytes: int = 0, files_total: int = 0, interval: float = 0.4):
        self._lock = threading.Lock()
        self.total_bytes = int(total_bytes or 0)
        self.files_total = int(files_total or 0)
        self._closed_bytes = 0
        self._active: Dict[int, int] = {}
        self._files_done = 0
        self._interval = interval
        self._last_emit = 0.0
        self._started = time.time()

    # --- tqdm 回调 ---------------------------------------------------
    def tick(self, bar: Any) -> None:
        with self._lock:
            self._active[id(bar)] = max(int(getattr(bar, "n", 0) or 0), 0)
            if self.total_bytes <= 0 and getattr(bar, "total", None):
                # API 没给出体积时，用 tqdm 自己看到的总量兜底
                self.total_bytes = int(bar.total)
        self._maybe_emit()

    def close(self, bar: Any) -> None:
        with self._lock:
            got = max(int(getattr(bar, "n", 0) or 0), 0)
            self._active.pop(id(bar), None)
            self._closed_bytes += got
            self._files_done += 1
        self._maybe_emit(force=True)

    # --- 上报 -------------------------------------------------------
    def snapshot(self) -> Dict[str, Any]:
        with self._lock:
            done = self._closed_bytes + sum(self._active.values())
            total = self.total_bytes
            percent = None
            if total > 0:
                percent = min(100.0, done / total * 100.0)
            elapsed = max(time.time() - self._started, 0.001)
            return {
                "done": done,
                "total": total,
                "percent": percent,
                "files_done": self._files_done,
                "files_total": max(self.files_total, self._files_done + len(self._active)),
                "rate": done / elapsed,
            }

    def _maybe_emit(self, force: bool = False) -> None:
        now = time.time()
        if not force and now - self._last_emit < self._interval:
            return
        self._last_emit = now
        snap = self.snapshot()
        parts = [human_bytes(snap["done"])]
        if snap["total"]:
            parts[0] += " / " + human_bytes(snap["total"])
        if snap["files_total"]:
            parts.append(f"{snap['files_done']}/{snap['files_total']} 个文件")
        if snap["rate"] and snap["done"] < snap["total"]:
            parts.append(human_bytes(snap["rate"]) + "/s")
        protocol.progress(
            "download",
            snap["percent"],
            " · ".join(parts),
            bytes=snap["done"],
            total_bytes=snap["total"],
            files_done=snap["files_done"],
            files_total=snap["files_total"],
        )

    def finish(self) -> None:
        snap = self.snapshot()
        protocol.progress(
            "download",
            100.0,
            f"{human_bytes(snap['done'])} · {snap['files_done']} 个文件",
            bytes=snap["done"],
            total_bytes=max(snap["total"], snap["done"]),
            files_done=snap["files_done"],
            files_total=max(snap["files_total"], snap["files_done"]),
        )


class _TrackedTqdm(object):
    """tqdm 子类工厂：把进度转发给 `_Progress`。"""

    @staticmethod
    def build(tracker: _Progress):
        from tqdm.auto import tqdm as _tqdm

        class Tracker(_tqdm):  # type: ignore[misc, valid-type]
            def update(self, n=1):  # noqa: D102
                super().update(n)
                if not self.disable:
                    tracker.tick(self)

            def close(self):  # noqa: D102
                if not self.disable:
                    tracker.close(self)
                super().close()

            def refresh(self, *args, **kwargs):  # noqa: D102
                super().refresh(*args, **kwargs)
                if not self.disable:
                    tracker.tick(self)

        return Tracker


def snapshot(repo: str, cache_dir: str, options: Optional[Dict[str, Any]] = None) -> str:
    """下载仓库快照，返回本地目录；过程中上报可续传的总进度。"""
    options = options or {}
    if not repo:
        raise RuntimeError("模型缺少 repo 配置")
    try:
        from huggingface_hub import snapshot_download
    except Exception as exc:  # pragma: no cover
        raise RuntimeError(
            "缺少 huggingface_hub，请先准备 python 环境（UI: 准备环境 / just env）: %s" % exc
        )

    ignore = options.get("ignore_patterns") or DEFAULT_IGNORE

    # 已经下完就直接返回：激活路径也会走到这里，没必要每条都闪一次 0%。
    base_kwargs = {
        "repo_id": repo,
        "cache_dir": cache_dir or None,
        "revision": options.get("revision"),
        "allow_patterns": options.get("allow_patterns"),
        "ignore_patterns": ignore,
    }
    try:
        cached = snapshot_download(**base_kwargs, local_files_only=True)
    except Exception:
        cached = None
    if cached:
        protocol.log(f"权重已在本地缓存，跳过下载：{cached}")
        return cached

    plan = plan_files(repo, options)
    total_bytes = sum(size for _, size in plan)
    tracker = _Progress(total_bytes, len(plan))
    protocol.progress(
        "download",
        0.0,
        f"开始下载 {repo}（{len(plan)} 个文件，{human_bytes(total_bytes) if total_bytes else '体积未知'}，endpoint={hf_endpoint()}）",
        bytes=0,
        total_bytes=total_bytes,
        files_done=0,
        files_total=len(plan),
    )

    kwargs: Dict[str, Any] = {
        **base_kwargs,
        "max_workers": int(options.get("max_workers", 4)),
    }

    def _run(with_progress: bool) -> str:
        extra = {"tqdm_class": _TrackedTqdm.build(tracker)} if with_progress else {}
        return snapshot_download(**kwargs, **extra)

    try:
        path = _run(with_progress=True)
    except TypeError as exc:
        # 老版本 huggingface_hub 不认 tqdm_class：退回无进度下载，别让下载本身失败
        protocol.log(f"当前 huggingface_hub 不支持进度回调（{exc}），改为无进度下载", "warn")
        protocol.progress("download", None, f"下载 {repo}（无进度上报）")
        path = _run(with_progress=False)

    tracker.finish()
    protocol.log(f"权重已下载到 {path}")
    return path


def extract_voices(local_path: str) -> List[str]:
    """尽量从仓库里识别可用说话人列表。"""
    candidates = [
        "speaker_map.json",
        "speakers.json",
        "speaker.json",
        "voices.json",
        "config.json",
    ]
    for name in candidates:
        path = os.path.join(local_path, name)
        if not os.path.exists(path):
            continue
        try:
            with open(path, "r", encoding="utf-8") as fh:
                data = json.load(fh)
        except Exception:
            continue

        if isinstance(data, list):
            items = data
        elif isinstance(data, dict):
            for key in ("speakers", "speaker_map", "voices", "speaker2id", "spk2id"):
                if isinstance(data.get(key), (list, dict)):
                    items = data[key]
                    break
            else:
                items = None
        else:
            items = None

        if isinstance(items, dict):
            keys = list(items.keys())
            if keys:
                return [str(k) for k in keys]
        elif isinstance(items, list) and items:
            out = []
            for item in items:
                if isinstance(item, dict):
                    out.append(str(item.get("id") or item.get("name") or item))
                else:
                    out.append(str(item))
            return out
    return []
