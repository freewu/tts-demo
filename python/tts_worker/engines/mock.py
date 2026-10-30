"""Mock 引擎：不依赖任何第三方库，用来验证整条链路。"""

from __future__ import annotations

import math
import os
from typing import Any, Dict, List, Optional

from .. import audio, protocol
from ..base import Config, Engine


class MockEngine(Engine):
    name = "mock"

    def load(self) -> Dict[str, Any]:
        protocol.log("Mock 引擎已加载（纯 Python，无外部依赖）")
        return {"voices": self.voices(), "sample_rate": self.cfg.sample_rate}

    def prefetch(self) -> Dict[str, Any]:
        protocol.log("Mock 引擎无需下载权重")
        return {"ok": True}

    def synthesize(
        self,
        text: str,
        voice: Optional[str],
        speed: float,
        out_path: str,
        extra: Optional[Dict[str, Any]] = None,
    ) -> Dict[str, Any]:
        sr = self.cfg.sample_rate or 22050
        voice = (voice or "sine").lower()
        # 每个字符 90ms，最短 0.4s
        per_char = 0.09 / max(0.25, min(4.0, speed))
        duration = max(0.4, len(text.strip() or "hello") * per_char)

        protocol.progress("synth", 10, f"生成 {voice} 波形 ({duration:.2f}s)")
        samples = (
            self._formant(duration, sr, text)
            if voice.startswith("formant")
            else self._sine(duration, sr, text)
        )
        audio.write_wav(out_path, samples, sr)
        protocol.progress("synth", 100, "完成")
        return {
            "audio_path": out_path,
            "sample_rate": sr,
            "duration_ms": audio.duration_ms(samples, sr),
            "meta": {"engine": self.name, "voice": voice, "bytes": os.path.getsize(out_path)},
        }

    def _sine(self, duration: float, sr: int, text: str) -> List[float]:
        base = 180 + (sum(ord(c) for c in text) % 120)
        n = int(duration * sr)
        out: List[float] = []
        for i in range(n):
            t = i / sr
            env = min(1.0, t / 0.05, (duration - t) / 0.08 if duration > t else 1.0)
            env = max(0.0, env) * 0.6
            # 简单的音节级振幅调制
            gate = 1.0 if int(t * 4) % 2 == 0 else 0.55
            out.append(math.sin(2 * math.pi * base * t) * env * gate)
        return out

    def _formant(self, duration: float, sr: int, text: str) -> List[float]:
        """三共振峰叠加 + 基频包络，听起来像“说话”的占位音。"""
        n = int(duration * sr)
        f0 = 110 + (len(text) % 40)
        formants = (700.0, 1220.0, 2600.0)
        out: List[float] = []
        for i in range(n):
            t = i / sr
            vib = 1.0 + 0.02 * math.sin(2 * math.pi * 5.0 * t)
            sample = 0.0
            for k, f in enumerate(formants):
                sample += (0.5 / (k + 1)) * math.sin(2 * math.pi * f * vib * t)
            sample += 0.35 * math.sin(2 * math.pi * f0 * vib * t)
            env = min(1.0, t / 0.06) * max(0.0, min(1.0, (duration - t) / 0.1))
            gate = 0.6 + 0.4 * abs(math.sin(2 * math.pi * 2.5 * t))
            out.append(sample * env * gate * 0.25)
        return out
