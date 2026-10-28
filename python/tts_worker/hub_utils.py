"""HuggingFace Hub 访问辅助（探测仓库结构 / 下载快照）。

显式支持 `HF_ENDPOINT`，方便用 hf-mirror.com 之类的镜像。
"""

from __future__ import annotations

import json
import os
import urllib.error
import urllib.request
from typing import Any, Dict, List, Optional

from . import protocol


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


def snapshot(repo: str, cache_dir: str, options: Optional[Dict[str, Any]] = None) -> str:
    """下载仓库快照，返回本地目录。"""
    options = options or {}
    if not repo:
        raise RuntimeError("模型缺少 repo 配置")
    try:
        from huggingface_hub import snapshot_download
    except Exception as exc:  # pragma: no cover
        raise RuntimeError(
            "缺少 huggingface_hub，请先准备 python 环境（UI: 准备环境 / just env）: %s" % exc
        )

    ignore = options.get("ignore_patterns") or [
        "*.md",
        "*.png",
        "*.jpg",
        "*.jpeg",
        "*.gif",
        "*.gitattributes",
        ".gitattributes",
    ]
    protocol.progress("download", None, f"开始下载 {repo}（endpoint={hf_endpoint()}）")
    path = snapshot_download(
        repo_id=repo,
        cache_dir=cache_dir or None,
        revision=options.get("revision"),
        allow_patterns=options.get("allow_patterns"),
        ignore_patterns=ignore,
        max_workers=int(options.get("max_workers", 4)),
    )
    protocol.progress("download", 100, f"权重就绪: {path}")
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
