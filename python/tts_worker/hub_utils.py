"""HuggingFace Hub 访问辅助（探测仓库结构 / 下载快照）。

显式支持 `HF_ENDPOINT`，方便用 hf-mirror.com 之类的镜像。

下载时会逐文件上报结构化进度（字节数 + 文件数），Go 服务端汇总成
`/api/models` 里的 `weights` 字段，UI 据此画进度条；进度只在内存里，
真正的续传靠 huggingface_hub 自己的 `.incomplete` 文件。

多个文件默认 4 路并行（`max_workers` / `TTS_DOWNLOAD_WORKERS` 可调），大文件先下；
进度回调靠临时替换 `huggingface_hub.utils.tqdm.tqdm`（0.3x 的 `hf_hub_download()`
已经不收 `tqdm_class=` 了），而且 worker 的 stderr 是管道、tqdm 会把自己 disable，
所以子类还得自己数字节。
"""

from __future__ import annotations

import concurrent.futures
import contextlib
import fnmatch
import inspect
import json
import os
import sys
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

# 同时下几个文件。镜像（hf-mirror）对并发比较敏感，太多容易 429；
# 太少又会让「N 个大文件」的大仓库尾巴拖很长。
DEFAULT_WORKERS = 4
MAX_WORKERS = 8


def download_workers(options: Optional[Dict[str, Any]] = None) -> int:
    """并发下载的文件数：清单里的 `max_workers` > 环境变量 > 默认 4。"""
    options = options or {}
    raw: Any = options.get("max_workers")
    if raw in (None, ""):
        raw = os.environ.get("TTS_DOWNLOAD_WORKERS", DEFAULT_WORKERS)
    try:
        count = int(raw)
    except (TypeError, ValueError):
        count = DEFAULT_WORKERS
    return max(1, min(count, MAX_WORKERS))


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


def _bar_done(bar: Any) -> int:
    """这条 bar 已经下了多少字节。

    tqdm 在 `disable=True`（stderr 不是 tty）时连 `n` 都不加，所以就绪数由
    我们的子类自己记在 `_tts_done` 上；老版本 / 外部传进来的 bar 退回看 `n`。
    """
    raw = getattr(bar, "_tts_done", None)
    if raw is None:
        raw = getattr(bar, "n", 0)
    try:
        return max(int(raw or 0), 0)
    except (TypeError, ValueError):
        return 0


class _Progress:
    """把多个文件的 tqdm 进度聚合成一条「总进度」，并节流上报。

    除了总字节数，还记住「当前在下的那个文件」（tqdm 的 desc 就是文件名），
    UI 可以显示成「3/12 文件 · model-00001.safetensors · 1.2 / 2.8 GiB · 42%」。

    并行下载时同时会有好几条 bar：总字节数是它们之和，「当前文件」取总体积
    最大的那条 —— 大文件决定下载什么时候结束，显示它不会一秒换一个名字。
    """

    def __init__(self, total_bytes: int = 0, files_total: int = 0, interval: float = 0.4):
        self._lock = threading.Lock()
        self.total_bytes = int(total_bytes or 0)
        self.files_total = int(files_total or 0)
        # 活着的 bar：bar 对象 → {name, done, total}
        # 用对象本身做键（而不是 id(bar)）：bar 被回收后 id 会复用，
        # 进而把另一条 bar 的进度盖掉。字典会顺手续住引用，close 时再摘。
        self._bars: Dict[Any, Dict[str, Any]] = {}
        # 已经关掉的 bar：文件名 → 已下字节（同一个文件可能开过好几条 bar）
        self._closed_files: Dict[str, int] = {}
        self._counted: set = set()
        self._anon = 0
        self._sizes: Dict[str, int] = {}
        self._files_done = 0
        self._interval = interval
        self._last_emit = 0.0
        self._started = time.time()

    # --- tqdm 回调 ---------------------------------------------------
    def tick(self, bar: Any) -> None:
        with self._lock:
            self._remember(bar)
            # API 没给体积时，用 bar 自己看到的总量兜底（按文件累加，
            # 不能拿「第一条 bar 的 total」当整个仓库的总量：并行时有 4 条）。
            name = self._bar_name(bar)
            total = getattr(bar, "total", None)
            if name and isinstance(total, (int, float)) and total > 0:
                self._sizes.setdefault(name, int(total))
        self._maybe_emit()

    def close(self, bar: Any) -> None:
        with self._lock:
            name = self._bar_name(bar)
            got = _bar_done(bar)
            self._bars.pop(bar, None)
            # 同一个文件可能有多条 bar（下载 / 落盘重建），按「取最大值」算，
            # 既不会重复计数，也不会因为重试而多算。匿名 bar 各自算一份。
            if name:
                key = name
            else:
                self._anon += 1
                key = f"#anon{self._anon}"
            if got > self._closed_files.get(key, 0):
                self._closed_files[key] = got
            if key not in self._counted:
                self._counted.add(key)
                self._files_done += 1
        self._maybe_emit(force=True)

    @staticmethod
    def _bar_name(bar: Any) -> str:
        """tqdm 条对应的文件名：优先用我们挂上去的真名，其次看 desc。"""
        name = str(getattr(bar, "_tts_file", "") or "").strip()
        if name:
            return name
        # 进度条被 disable 时 tqdm 不会存 `desc`，退回我们在 __init__ 里接住的那份
        desc = str(getattr(bar, "_tts_desc", "") or getattr(bar, "desc", "") or "").strip()
        desc = desc.rstrip(": ").strip()
        for suffix in (": downloading bytes", ": reconstructing file"):
            if desc.endswith(suffix):
                desc = desc[: -len(suffix)]
                break
        return desc

    def _remember(self, bar: Any) -> None:
        """记下一个 tqdm 条对应的文件名与它自己的总字节数。"""
        name = self._bar_name(bar)
        total = getattr(bar, "total", None)
        self._bars[bar] = {
            "name": name,
            "done": _bar_done(bar),
            "total": int(total) if isinstance(total, (int, float)) and total > 0 else 0,
        }

    def expect(self, name: str, size: int) -> None:
        """预先登记文件名：体积未知的仓库也能先把总数算准。"""
        with self._lock:
            self._sizes[name] = int(size or 0)

    def _done_bytes(self) -> int:
        """已下的字节数：同一个文件的多条 bar 取最大值，不重复累加。"""
        per_file: Dict[str, int] = dict(self._closed_files)
        for bar, info in self._bars.items():
            key = info["name"] or f"#{id(bar)}"
            per_file[key] = max(per_file.get(key, 0), info["done"])
        return sum(per_file.values())

    # --- 上报 -------------------------------------------------------
    def snapshot(self) -> Dict[str, Any]:
        with self._lock:
            done = self._done_bytes()
            total = max(self.total_bytes, sum(self._sizes.values()))
            percent = None
            if total > 0:
                percent = min(100.0, done / total * 100.0)
            elapsed = max(time.time() - self._started, 0.001)
            active = [b for b in self._bars.values() if b["name"]]
            active_keys = {b["name"] or f"#{id(bar)}" for bar, b in self._bars.items()}
            # 并行时显示体积最大的那个（尾巴由它决定），不要一秒换一个名字
            cur = max(active, key=lambda b: (b["total"], b["done"])) if active else {}
            return {
                "done": done,
                "total": total,
                "percent": percent,
                "files_done": self._files_done,
                "files_total": max(self.files_total, self._files_done + len(active_keys)),
                "files_active": len({b["name"] for b in active}),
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
        if snap["files_active"] > 1:
            parts.append(f"{snap['files_active']} 个文件并行")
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


# 每个下载线程「此刻在下的文件」。hub 自己造 tqdm 条，`desc` 会被截断成
# `(…)00001-of-00002.safetensors`，所以下载线程本地再记一份真名。
_download_local = threading.local()


class _TrackedTqdm(object):
    """tqdm 子类工厂：把进度转发给 `_Progress`。

    `name` 为空时按「当前线程正在下的文件」补上；hub 内部（下载 / 落盘重建）
    会开不止一条 bar，靠这个真名把它们归到同一个文件上。
    """

    @staticmethod
    def build(tracker: _Progress, name: str = ""):
        from tqdm.auto import tqdm as _tqdm

        class Tracker(_tqdm):  # type: ignore[misc, valid-type]
            # 这个 bar 对应哪个仓库文件；`desc` 只能当兜底（会被截断/改写）
            _tts_file = name

            def __init__(self, *args, **kwargs):  # noqa: D102
                # hub 的 `utils.tqdm` 会传 `name=`，基类 tqdm 不认
                kwargs.pop("name", None)
                # `disable=True` 时 tqdm.__init__ 会直接 return，连 desc 都不存，
                # 所以先把描述自己接住（UI 要用它当文件名兜底）。
                self._tts_desc = str(kwargs.get("desc") or "")
                super().__init__(*args, **kwargs)
                if not self._tts_file:
                    self._tts_file = getattr(_download_local, "file", "") or ""
                # stderr 不是 tty 时 tqdm 会把自己 disable 掉，连 `n` 都不再累加；
                # 自己记一份，UI 的进度条才动得起来。
                initial = kwargs.get("initial") or 0
                self._tts_done = max(int(initial or 0), 0)

            def update(self, n=1):  # noqa: D102
                try:
                    self._tts_done = max(self._tts_done + int(n or 0), 0)
                except (TypeError, ValueError):
                    pass
                super().update(n)
                tracker.tick(self)

            def close(self):  # noqa: D102
                tracker.close(self)
                super().close()

            def refresh(self, *args, **kwargs):  # noqa: D102
                super().refresh(*args, **kwargs)
                tracker.tick(self)

        return Tracker


def _accepts_tqdm_class(fn: Any) -> bool:
    """这个版本的 `hf_hub_download()` 收不收 `tqdm_class=`。"""
    try:
        return "tqdm_class" in inspect.signature(fn).parameters
    except (TypeError, ValueError):  # 内建 / 被装饰过，当作不支持
        return False


@contextlib.contextmanager
def _track_hub_progress(tracker: _Progress):
    """把 hub 下载时用的 tqdm 换成会回报进度的子类。

    0.3x 的 `hf_hub_download()` 已经没有 `tqdm_class` 参数了，但它画条时统一走
    `huggingface_hub.utils.tqdm` 里的全局 `tqdm`；换掉这个名字就能重新拿到
    「每个文件一条 bar」。下完恢复，不影响同一进程里的别的库。
    """
    try:
        import huggingface_hub.utils.tqdm  # noqa: F401  确保子模块已加载

        module = sys.modules["huggingface_hub.utils.tqdm"]
        original = module.tqdm
    except Exception:  # pragma: no cover - 没有 hub / 目录结构变了
        yield False
        return
    module.tqdm = _TrackedTqdm.build(tracker)
    try:
        yield True
    finally:
        module.tqdm = original


def _progress_context(tracker: _Progress, hub_download: Any):
    """返回 (上下文管理器, 是否能拿到进度)。"""
    if _accepts_tqdm_class(hub_download):
        return contextlib.nullcontext(True)
    return _track_hub_progress(tracker)


def _fetch_file(
    repo: str,
    cache_dir: str,
    revision: Optional[str],
    name: str,
    tracker: _Progress,
    hub_download: Any,
    with_tqdm_class: bool,
) -> None:
    """下一个文件（线程里跑）。只依赖 `.incomplete`，天然续传。"""
    _download_local.file = name
    try:
        kwargs: Dict[str, Any] = {
            "repo_id": repo,
            "filename": name,
            "cache_dir": cache_dir or None,
            "revision": revision,
        }
        if with_tqdm_class:
            kwargs["tqdm_class"] = _TrackedTqdm.build(tracker, name)
        hub_download(**kwargs)
    finally:
        _download_local.file = ""


def _download_plan(
    repo: str,
    cache_dir: str,
    options: Dict[str, Any],
    plan: List[Tuple[str, int]],
    tracker: _Progress,
    hub_download: Any,
) -> None:
    """按计划把文件下完（可能并行）。有文件失败就把失败的文件一起报出来。"""
    workers = download_workers(options)
    revision = options.get("revision")
    with_tqdm_class = _accepts_tqdm_class(hub_download)
    failures: List[Tuple[str, Exception]] = []

    if workers <= 1 or len(plan) <= 1:
        for name, _size in plan:
            try:
                _fetch_file(repo, cache_dir, revision, name, tracker, hub_download, with_tqdm_class)
            except Exception as exc:
                failures.append((name, exc))
                break
    else:
        with concurrent.futures.ThreadPoolExecutor(
            max_workers=workers, thread_name_prefix="tts-download"
        ) as pool:
            futures = {
                pool.submit(
                    _fetch_file,
                    repo,
                    cache_dir,
                    revision,
                    name,
                    tracker,
                    hub_download,
                    with_tqdm_class,
                ): name
                for name, _size in plan
            }
            for future in concurrent.futures.as_completed(futures):
                try:
                    future.result()
                except concurrent.futures.CancelledError:
                    continue
                except Exception as exc:  # 连接重置 / 404 / 磁盘满……
                    failures.append((futures[future], exc))
                    # 已经排队的别再开了；开跑的那几个没法中断，等它们收尾
                    for other in futures:
                        other.cancel()

    if not failures:
        return
    name, exc = failures[0]
    extra = f"（另有 {len(failures) - 1} 个文件也失败了）" if len(failures) > 1 else ""
    raise RuntimeError(
        f"下载 {repo} 失败（{name}）：{exc}{extra}\n"
        "已下完的文件会留在缓存里，点「继续下载」从断点接着下；"
        f"镜像限流（429）时把并发调小：清单里写 max_workers，或设 TTS_DOWNLOAD_WORKERS=1（当前 {workers}）。"
    )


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
        path = snapshot_download(**base_kwargs, max_workers=download_workers(options))
        protocol.log(f"权重已下载到 {path}")
        return path

    total_bytes = sum(size for _, size in plan)
    tracker = _Progress(total_bytes, len(plan))
    workers = download_workers(options)
    protocol.progress(
        "download",
        0.0,
        f"开始下载 {repo}（{len(plan)} 个文件，{human_bytes(total_bytes) if total_bytes else '体积未知'}，"
        f"{workers} 路并行，endpoint={hf_endpoint()}）",
        bytes=0,
        total_bytes=total_bytes,
        files_done=0,
        files_total=len(plan),
    )

    # 逐个文件走 hf_hub_download()，而不是直接 snapshot_download()：
    # snapshot 会把每个文件的 tqdm 换成内部聚合条，文件名就丢了，UI 只能
    # 显示「Downloading bytes」。自己下就能把真文件名带进 bar，并天然继承
    # `.incomplete` 续传；多个文件之间再用线程池并行。
    #
    # 大文件先下：并行的尾巴由最大的那个文件决定，放最后下会白等很久。
    ordered = sorted(plan, key=lambda item: item[1], reverse=True)
    for name, size in ordered:
        tracker.expect(name, size)

    with _progress_context(tracker, hf_hub_download) as tracked:
        if not tracked:
            protocol.progress(
                "download", None, f"下载 {repo}（{len(plan)} 个文件，无逐文件进度）"
            )
        _download_plan(repo, cache_dir, options, ordered, tracker, hf_hub_download)

    # 文件都下过一遍了，这里只让 hub 把快照目录拼出来（不再联网）
    path = snapshot_download(**base_kwargs, local_files_only=True)
    if tracked:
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
