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


def read_wav(path: str) -> List[float]:
    """读回 WAV（多声道取均值混单声道），返回 [-1, 1] 浮点样本。

    第三方 TTS 引擎（coqui / edge）写出来的 wav 编码不一定是 16bit，
    装了 soundfile 就交给它（float32 / int24 / 多声道都能读），
    没装时退回标准库，只保证 16bit PCM。
    """
    try:
        import soundfile as sf  # type: ignore

        data, _ = sf.read(path, dtype="float32", always_2d=True)
        frames = data.tolist()
        return [float(sum(row) / len(row)) for row in frames] if frames else []
    except ImportError:
        pass
    except Exception:
        # soundfile 读不了（极少数格式）→ 再试标准库
        pass

    with wave.open(path, "rb") as wf:
        channels = wf.getnchannels()
        width = wf.getsampwidth()
        frames = wf.readframes(wf.getnframes())
    if width != 2:
        raise ValueError(
            f"标准库只能读 16bit PCM wav（实际 {width * 8}bit），"
            f"请安装 soundfile 后重试：{path}"
        )
    count = len(frames) // 2
    data = struct.unpack("<%dh" % count, frames[: count * 2])
    samples = [v / 32768.0 for v in data]
    if channels > 1:
        samples = [
            sum(samples[i : i + channels]) / channels
            for i in range(0, len(samples) - channels + 1, channels)
        ]
    return samples


def wav_duration_ms(path: str) -> int:
    """只读文件头算时长（不解码样本），报告时长时用它更稳。"""
    try:
        with wave.open(path, "rb") as wf:
            rate = wf.getframerate() or 0
            frames = wf.getnframes()
        if rate:
            return int(frames / float(rate) * 1000)
    except Exception:
        pass
    try:
        import soundfile as sf  # type: ignore

        info = sf.info(path)
        if info.samplerate:
            return int(info.frames / float(info.samplerate) * 1000)
    except Exception:
        pass
    return 0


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


# MPEG 音频帧头查表（Layer III）：bitrate(kbps) / 采样率 / 每帧采样数
_MP3_BITRATES = {
    # (version_is_mpeg1, layer3)
    1: [0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320],
    2: [0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160],
}
_MP3_SAMPLE_RATES = {
    # 版本位：3=MPEG1, 2=MPEG2, 0=MPEG2.5
    3: [44100, 48000, 32000],
    2: [22050, 24000, 16000],
    0: [11025, 12000, 8000],
}


def mp3_estimate_duration_ms(size_bytes: int, bitrate_kbps: int = 48) -> int:
    """按字节数粗估时长（拿不到帧头时的兜底）。"""
    if size_bytes <= 0 or bitrate_kbps <= 0:
        return 0
    return int(size_bytes * 8 / float(bitrate_kbps))


def mp3_duration_ms(path: str) -> int:
    """逐帧解析 mp3 得到时长（毫秒）；解析不出来就退回按体积估算。

    edge-tts 输出的 24kHz/48kbps 文件用体积估算会差几个百分点，而且一旦码率
    变了（VBR）就完全不准，所以这里数帧。
    """
    try:
        with open(path, "rb") as f:
            data = f.read()
    except OSError:
        return 0
    if len(data) < 4:
        return 0

    pos = 0
    # 跳过 ID3v2 标签（"ID3" + 版本 2 字节 + 标志 1 字节 + syncsafe 长度 4 字节）
    if data[:3] == b"ID3" and len(data) >= 10:
        size = 0
        for byte in data[6:10]:
            size = (size << 7) | (byte & 0x7F)
        pos = 10 + size

    total_samples = 0
    sample_rate = 0
    frames = 0
    while pos + 4 <= len(data):
        if data[pos] != 0xFF or (data[pos + 1] & 0xE0) != 0xE0:
            pos += 1
            continue
        version = (data[pos + 1] >> 3) & 0x03  # 3=MPEG1, 2=MPEG2, 0=MPEG2.5
        layer = (data[pos + 1] >> 1) & 0x03  # 1=Layer III
        bitrate_idx = (data[pos + 2] >> 4) & 0x0F
        rate_idx = (data[pos + 2] >> 2) & 0x03
        padding = (data[pos + 2] >> 1) & 0x01
        if version == 1 or layer != 1 or bitrate_idx in (0, 15) or rate_idx == 3:
            pos += 1
            continue

        table = _MP3_BITRATES[1 if version == 3 else 2]
        bitrate = table[bitrate_idx] * 1000
        sample_rate = _MP3_SAMPLE_RATES[version][rate_idx]
        samples = 1152 if version == 3 else 576
        # Layer III 帧长：MPEG1 = 144*bitrate/sr，MPEG2/2.5 = 72*bitrate/sr
        coef = 144 if version == 3 else 72
        frame_len = coef * bitrate // sample_rate + padding
        if frame_len <= 4:
            pos += 1
            continue

        total_samples += samples
        frames += 1
        pos += frame_len

    if frames == 0 or sample_rate == 0:
        return mp3_estimate_duration_ms(len(data))
    return int(total_samples * 1000 / sample_rate)
