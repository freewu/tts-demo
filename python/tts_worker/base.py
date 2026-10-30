"""引擎基类与公共配置。"""

from __future__ import annotations

import json
import os
import time
from dataclasses import dataclass, field
from typing import Any, Dict, List, Optional, Tuple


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
        extra: Optional[Dict[str, Any]] = None,
    ) -> Dict[str, Any]:
        """合成到 out_path，返回 {"audio_path","sample_rate","duration_ms"}。

        `extra` 是请求里透传下来的额外参数（目前主要是克隆音色的
        `ref_audio` / `ref_text`），不认识的引擎直接忽略。
        """
        raise NotImplementedError

    # --- 工具 -------------------------------------------------------
    @staticmethod
    def dumps(obj: Any) -> str:
        return json.dumps(obj, ensure_ascii=False)

    @staticmethod
    def reference(extra: Optional[Dict[str, Any]]) -> Tuple[Optional[str], Optional[str]]:
        """从 extra 里取克隆参考音频 (路径, 参考文本)。

        没给路径时返回 (None, 参考文本)，让调用方回落到内置音色；
        给了路径但文件不在了就抛 EngineError（多半是用户把库里的文件删了）。
        """
        if not extra:
            return None, None
        raw = str(extra.get("ref_audio") or "").strip()
        ref_text = str(extra.get("ref_text") or "").strip() or None
        if not raw:
            return None, ref_text
        if not os.path.isfile(raw):
            raise EngineError(f"参考音频不存在：{raw}（是不是被删了？重新上传一次）")
        return raw, ref_text
