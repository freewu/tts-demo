"""HuggingFace Hub 访问辅助（探测仓库结构 / 下载快照）。

显式支持 `HF_ENDPOINT`，方便用 hf-mirror.com 之类的镜像。

下载时会逐文件上报结构化进度（字节数 + 文件数），Go 服务端汇总成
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
    """把多个文件的 tqdm 进度聚合成一条「总进度」，并节流上报。

    除了总字节数，还记住「当前在下的那个文件」（tqdm 的 desc 就是文件名），
    UI 可以显示成「3/12 文件 · model-00001.safetensors · 1.2 / 2.8 GiB · 42%」。
    """

    def __init__(self, total_bytes: int = 0, files_total: int = 0, interval: float = 0.4):
        self._lock = threading.Lock()
        self.total_bytes = int(total_bytes or 0)
        self.files_total = int(files_total or 0)
        self._closed_bytes = 0
        self._active: Dict[int, int] = {}
        self._bars: Dict[int, Dict[str, Any]] = {}
        self._closed_files: Dict[str, int] = {}
        self._counted: set = set()
        self._sizes: Dict[str, int] = {}
        self._files_done = 0
        self._interval = interval
        self._last_emit = 0.0
        self._started = time.time()

    # --- tqdm 回调 ---------------------------------------------------
    def tick(self, bar: Any) -> None:
        with self._lock:
            self._active[id(bar)] = max(int(getattr(bar, "n", 0) or 0), 0)
            self._remember(bar)
            if self.total_bytes <= 0 and getattr(bar, "total", None):
                # API 没给出体积时，用 tqdm 自己看到的总量兜底
                self.total_bytes = int(bar.total)
        self._maybe_emit()

    def close(self, bar: Any) -> None:
        with self._lock:
            name = self._bar_name(bar)
            got = max(int(getattr(bar, "n", 0) or 0), 0)
            self._active.pop(id(bar), None)
            self._bars.pop(id(bar), None)
            # 同一个文件可能有多条 bar（下载 / 落盘重建），按「取最大值」算，
            # 既不会重复计数，也不会因为重试而多算。
            prev = self._closed_files.get(name, 0)
            if got > prev:
                self._closed_bytes += got - prev
                self._closed_files[name] = got
            if name not in self._counted:
                self._counted.add(name)
                self._files_done += 1
        self._maybe_emit(force=True)

    @staticmethod
    def _bar_name(bar: Any) -> str:
        """tqdm 条对应的文件名：优先用我们挂上去的真名，其次看 desc。"""
        name = str(getattr(bar, "_tts_file", "") or "").strip()
        if name:
            return name
        desc = str(getattr(bar, "desc", "") or "").strip()
        for suffix in (": downloading bytes", ": reconstructing file"):
            if desc.endswith(suffix):
                desc = desc[: -len(suffix)]
        return desc

    def _remember(self, bar: Any) -> None:
        """记下一个 tqdm 条对应的文件名与它自己的总字节数。"""
        name = self._bar_name(bar)
        total = getattr(bar, "total", None)
        self._bars[id(bar)] = {
            "name": name,
            "done": max(int(getattr(bar, "n", 0) or 0), 0),
            "total": int(total) if isinstance(total, (int, float)) and total > 0 else 0,
        }

    def expect(self, name: str, size: int) -> None:
        """预先登记文件名：体积未知的仓库也能先把总数算准。"""
        with self._lock:
            self._sizes[name] = int(size or 0)

    def _current(self) -> Dict[str, Any]:
        """返回下得最多的那个未完成文件（就是「当前文件」）。"""
        bars = [b for b in self._bars.values() if b["name"]]
        if not bars:
            return {}
        return max(bars, key=lambda b: b["done"])

    # --- 上报 -------------------------------------------------------
    def snapshot(self) -> Dict[str, Any]:
        with self._lock:
            done = self._closed_bytes + sum(self._active.values())
            total = max(self.total_bytes, sum(self._sizes.values()))
            percent = None
            if total > 0:
                percent = min(100.0, done / total * 100.0)
            elapsed = max(time.time() - self._started, 0.001)
            cur = self._current()
            return {
                "done": done,
                "total": total,
                "percent": percent,
                "files_done": self._files_done,
                "files_total": max(self.files_total, self._files_done + len(self._active)),
                "rate": done / elapsed,
                "file": cur.get("name") or None,
                "file_done": cur.get("done", 0),
                "file_total": cur.get("total", 0),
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
            file=snap["file"],
            file_bytes=min(snap["file_done"], snap["file_total"]) if snap["file_total"] else snap["file_done"],
            file_total_bytes=snap["file_total"] or None,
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
    def build(tracker: _Progress, file_name: str = ""):
        from tqdm.auto import tqdm as _tqdm

        class Tracker(_tqdm):  # type: ignore[misc, valid-type]
            # 这个 bar 对应哪个仓库文件；`desc` 只能当兜底（会被截断/改写）
            _tts_file = file_name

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
        from huggingface_hub import hf_hub_download, snapshot_download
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
    if not plan:
        # 拿不到文件清单（镜像不支持 /api/models）就交给 hub 自己排
        protocol.progress("download", None, f"下载 {repo}（无进度上报）")
        path = snapshot_download(**base_kwargs, max_workers=int(options.get("max_workers", 4)))
        protocol.log(f"权重已下载到 {path}")
        return path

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

    # 逐个文件下而不是直接 snapshot_download()：新版 huggingface_hub 的
    # snapshot 会把每个文件的 tqdm 换成 _AggregatedTqdm（内部聚合条），
    # 文件名就丢了，UI 只能显示「Downloading bytes」。自己走 hf_hub_download
    # 就能把真文件名带进 bar，并天然继承 .incomplete 续传。
    for name, size in plan:
        tracker.expect(name, size)
    for name, _size in plan:
        try:
            hf_hub_download(
                repo_id=repo,
                filename=name,
                cache_dir=cache_dir or None,
                revision=options.get("revision"),
                tqdm_class=_TrackedTqdm.build(tracker, name),
            )
        except TypeError as exc:
            # 老版本 huggingface_hub 不认 tqdm_class：退回无进度下载
            protocol.log(f"当前 huggingface_hub 不支持进度回调（{exc}），改为无进度下载", "warn")
            protocol.progress("download", None, f"下载 {repo}（无进度上报）")
            path = snapshot_download(**base_kwargs, max_workers=int(options.get("max_workers", 4)))
            tracker.finish()
            protocol.log(f"权重已下载到 {path}")
            return path

    # 单个文件都下过一遍了，这里只让 hub 把快照目录拼出来（不再联网）
    path = snapshot_download(**base_kwargs, local_files_only=True)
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
