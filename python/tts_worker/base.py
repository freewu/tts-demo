"""引擎基类与公共配置。"""

from __future__ import annotations

import json
import os
import time
from dataclasses import dataclass, field
from typing import Any, Dict, List, Optional


@dataclass
class Config:
    model_id: str
    model_name: str
    engine: str
    repo: str = ""
    sample_rate: int = 24000
    voices: List[Dict[str, Any]] = field(default_factory=list)
    options: Dict[str, Any] = field(default_factory=dict)
    cache_dir: str = ""
    out_dir: str = ""

    @property
    def option(self) -> Dict[str, Any]:
        return self.options or {}

    def out_path(self, ext: str = "wav") -> str:
        os.makedirs(self.out_dir or ".", exist_ok=True)
        name = f"{self.model_id}-{int(time.time() * 1000)}-{os.getpid()}.{ext}"
        return os.path.join(self.out_dir or ".", name)


class EngineError(RuntimeError):
    """可预期的引擎错误，消息会直接透出到 UI。"""


class Engine:
    """所有引擎的接口。子类至少实现 load / synthesize。"""

    name = "base"

    def __init__(self, cfg: Config) -> None:
        self.cfg = cfg

    # --- 生命周期 ---------------------------------------------------
    def load(self) -> Dict[str, Any]:
        """加载模型，返回附带信息（例如 {"voices": [...]}）。"""
        raise NotImplementedError

    def prefetch(self) -> Dict[str, Any]:
        """只下载权重，不加载进内存。默认等同于 load 后释放。"""
        raise NotImplementedError

    def shutdown(self) -> None:
        """释放资源（可选实现）。"""

    # --- 能力 -------------------------------------------------------
    def voices(self) -> List[str]:
        return [v.get("id", "default") for v in self.cfg.voices] or ["default"]

    def info(self) -> Dict[str, Any]:
        return {
            "engine": self.name,
            "model_id": self.cfg.model_id,
            "repo": self.cfg.repo,
            "sample_rate": self.cfg.sample_rate,
            "voices": self.voices(),
        }

    def synthesize(
        self,
        text: str,
        voice: Optional[str],
        speed: float,
        out_path: str,
    ) -> Dict[str, Any]:
        """合成到 out_path，返回 {"audio_path","sample_rate","duration_ms"}。"""
        raise NotImplementedError

    # --- 工具 -------------------------------------------------------
    @staticmethod
    def dumps(obj: Any) -> str:
        return json.dumps(obj, ensure_ascii=False)
