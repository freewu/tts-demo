"""Edge TTS 引擎：在线合成，无需下载权重，用作基线对照。"""

from __future__ import annotations

import asyncio
import os
from typing import Any, Dict, Optional

from .. import audio, protocol
from ..base import Config, Engine, EngineError

DEFAULT_VOICE = "zh-CN-XiaoxiaoNeural"


class EdgeEngine(Engine):
    name = "edge"

    def _import(self):
        try:
            import edge_tts
        except Exception as exc:
            raise EngineError(
                "缺少 edge-tts 依赖，请准备 python 环境（UI: 准备环境 / just env）。原始错误: %s"
                % exc
            )
        return edge_tts

    def load(self) -> Dict[str, Any]:
        self._import()
        protocol.log("edge-tts 就绪（在线合成，需联网）")
        return {"voices": self.voices(), "sample_rate": 24000}

    def prefetch(self) -> Dict[str, Any]:
        self._import()
        return {"ok": True}

    def synthesize(
        self,
        text: str,
        voice: Optional[str],
        speed: float,
        out_path: str,
        extra: Optional[Dict[str, Any]] = None,
    ) -> Dict[str, Any]:
        edge_tts = self._import()
        voice = voice or DEFAULT_VOICE
        rate = f"{int(round((max(0.25, min(4.0, speed)) - 1.0) * 100)):+d}%"
        if not out_path.lower().endswith(".mp3"):
            out_path = os.path.splitext(out_path)[0] + ".mp3"

        protocol.progress("synth", 10, f"请求 edge-tts（voice={voice}, rate={rate}）")

        async def _run() -> None:
            communicate = edge_tts.Communicate(text, voice, rate=rate)
            await communicate.save(out_path)

        try:
            asyncio.run(_run())
        except Exception as exc:
            raise EngineError(f"edge-tts 合成失败（需要联网）: {exc}")

        if not os.path.exists(out_path):
            raise EngineError("edge-tts 未生成音频文件")

        size = os.path.getsize(out_path)
        protocol.progress("synth", 100, f"完成（{size} 字节）")
        return {
            "audio_path": out_path,
            "sample_rate": 24000,
            "duration_ms": audio.mp3_duration_ms(out_path),
            "meta": {"engine": self.name, "voice": voice, "rate": rate, "bytes": size},
        }
