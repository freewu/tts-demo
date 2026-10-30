"""引擎工厂。"""

from __future__ import annotations

from typing import Dict, Type

from ..base import Config, Engine, EngineError

_REGISTRY: Dict[str, str] = {
    "edge": "tts_worker.engines.edge:EdgeEngine",
    "hf-transformers": "tts_worker.engines.hf:HfTransformersEngine",
    "breeze": "tts_worker.engines.breeze:BreezeEngine",
    "kokoro": "tts_worker.engines.kokoro:KokoroEngine",
    "chattts": "tts_worker.engines.chattts:ChatTTSEngine",
    "qwen-tts": "tts_worker.engines.qwen_tts:QwenTTSEngine",
    "external": "tts_worker.engines.external:ExternalEngine",
    "coqui": "tts_worker.engines.coqui:CoquiEngine",
    "indextts": "tts_worker.engines.indextts:IndexTTSEngine",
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
