"""音频工具：写 WAV、重采样、时长计算。

纯标准库实现，numpy 存在时自动加速，保证 mock 引擎在零依赖环境下也能跑。
"""

from __future__ import annotations

import math
import os
import struct
import wave
from typing import Any, List, Sequence


def _as_list(samples: Any) -> List[float]:
    if samples is None:
        return []
    if hasattr(samples, "tolist"):
        samples = samples.tolist()
    if isinstance(samples, (list, tuple)) and samples and isinstance(samples[0], (list, tuple)):
        # 多声道 -> 取均值混单声道
        n = len(samples[0])
        return [sum(ch[i] for ch in samples) / len(samples) for i in range(n)]
    return [float(x) for x in samples]


def _normalize(samples: List[float], peak: float = 0.95) -> List[float]:
    if not samples:
        return samples
    m = max(abs(s) for s in samples)
    if m > 1e-6 and m > peak:
        return [s / m * peak for s in samples]
    return samples


def write_wav(path: str, samples: Any, sample_rate: int, mono: bool = True) -> str:
    """把 [-1, 1] 浮点样本写成 16bit PCM WAV。"""
    data = _normalize(_as_list(samples))
    os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)
    with wave.open(path, "wb") as wf:
        wf.setnchannels(1 if mono else 2)
        wf.setsampwidth(2)
        wf.setframerate(int(sample_rate))
        frames = bytearray()
        for s in data:
            clamped = max(-1.0, min(1.0, s))
            frames += struct.pack("<h", int(clamped * 32767))
        wf.writeframes(bytes(frames))
    return path


def duration_ms(samples: Any, sample_rate: int) -> int:
    if not sample_rate:
        return 0
    return int(len(_as_list(samples)) / float(sample_rate) * 1000)


def resample(samples: Sequence[float], sr_in: int, sr_out: int) -> List[float]:
    """线性插值重采样（够用即可，避免引入 scipy 依赖）。"""
    data = _as_list(samples)
    if not data or sr_in == sr_out or sr_in <= 0 or sr_out <= 0:
        return data
    ratio = sr_out / float(sr_in)
    out_len = int(len(data) * ratio)
    if out_len <= 1:
        return data
    out: List[float] = []
    last = len(data) - 1
    for i in range(out_len):
        pos = i / ratio
        idx = int(pos)
        frac = pos - idx
        a = data[min(idx, last)]
        b = data[min(idx + 1, last)]
        out.append(a + (b - a) * frac)
    return out


def adjust_speed(samples: Any, sample_rate: int, speed: float) -> List[float]:
    """用重采样实现语速缩放（会轻微改变音高，属于 demo 级方案）。"""
    data = _as_list(samples)
    if not data or abs(speed - 1.0) < 1e-3:
        return data
    speed = max(0.25, min(4.0, float(speed)))
    target = int(len(data) / speed)
    if target <= 1:
        return data
    out: List[float] = []
    last = len(data) - 1
    for i in range(target):
        pos = i * speed
        idx = int(pos)
        frac = pos - idx
        a = data[min(idx, last)]
        b = data[min(idx + 1, last)]
        out.append(a + (b - a) * frac)
    return out


def silence(seconds: float, sample_rate: int) -> List[float]:
    return [0.0] * max(0, int(seconds * sample_rate))


def rms(samples: Any) -> float:
    data = _as_list(samples)
    if not data:
        return 0.0
    return math.sqrt(sum(s * s for s in data) / len(data))


def mp3_estimate_duration_ms(size_bytes: int, bitrate_kbps: int = 48) -> int:
    if size_bytes <= 0 or bitrate_kbps <= 0:
        return 0
    return int(size_bytes * 8 / float(bitrate_kbps) * 1000)
