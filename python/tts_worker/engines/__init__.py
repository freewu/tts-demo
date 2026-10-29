"""引擎工厂。"""

from __future__ import annotations

from typing import Dict, Type

from ..base import Config, Engine, EngineError

_REGISTRY: Dict[str, str] = {
    "mock": "tts_worker.engines.mock:MockEngine",
    "edge": "tts_worker.engines.edge:EdgeEngine",
    "hf-transformers": "tts_worker.engines.hf:HfTransformersEngine",
    "coqui": "tts_worker.engines.coqui:CoquiEngine",
}


def available() -> Dict[str, str]:
    return dict(_REGISTRY)


def create(cfg: Config) -> Engine:
    target = _REGISTRY.get(cfg.engine)
    if not target:
        raise EngineError(
            f"未知引擎: {cfg.engine}（可用：{', '.join(sorted(_REGISTRY))}）"
        )
    module_name, _, class_name = target.partition(":")
    module = __import__(module_name, fromlist=[class_name])
    cls: Type[Engine] = getattr(module, class_name)
    return cls(cfg)
