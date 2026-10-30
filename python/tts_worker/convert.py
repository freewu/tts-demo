"""把任意音频转成参考音频库要的 16bit PCM 单声道 wav。

零样本克隆（XTTS / Breeze / ChatTTS / Qwen3-TTS）真正吃的是「一段几秒的
人声」，但用户在文件选择器里挑出来的常常是手机录音的 m4a / 网上下的 mp3。
各引擎解码这些格式的能力参差不齐（libsndfile 版本、torchcodec 装没装），
所以入库前先统一成 wav：之后所有引擎读到的都是同一种东西。

解码来源按可用性排队：
1. soundfile（libsndfile，wav/flac/mp3/ogg/aiff 都能读）；
2. 标准库 wave（只认 16bit PCM wav，兜底）；
3. 系统里装了 ffmpeg 的话，最省事——m4a/aac/wma 这些也能走。

进度走 protocol.progress，Go 服务端会转成 SSE 事件，界面就能显示
「正在转换 …」。命令行用法：

    python -m tts_worker convert --in ref.m4a --out /tmp/ref.wav
"""

from __future__ import annotations

import json
import os
import shutil
import struct
import subprocess
import wave
from typing import Any, Dict, List, Optional, Tuple

from . import audio, protocol

# 已经不需要转的扩展名（wav 直接复制，省一次解码）
WAV_EXTS = (".wav",)

class ConvertError(RuntimeError):
    """转换失败（格式读不了、文件坏了、ffmpeg 也没装）。"""


def _describe(exc: BaseException) -> str:
    """异常说明：`EOFError()` 的 str 是空的，那就用类型名顶上。"""
    text = str(exc).strip()
    if text:
        return text
    return type(exc).__name__


def _emit(stage: str, percent: Optional[float], message: str) -> None:
    protocol.progress(stage, percent, message)


def _read_with_soundfile(path: str) -> Tuple[List[List[float]], int]:
    import soundfile as sf  # type: ignore

    data, rate = sf.read(path, dtype="float32", always_2d=True)
    if not rate:
        raise ConvertError("读不出采样率")
    return [list(map(float, row)) for row in data.tolist()], int(rate)


def _read_with_wave(path: str) -> Tuple[List[List[float]], int]:
    with wave.open(path, "rb") as wf:
        channels = wf.getnchannels()
        width = wf.getsampwidth()
        rate = wf.getframerate()
        frames = wf.readframes(wf.getnframes())
    if width != 2:
        raise ConvertError(
            f"标准库只能读 16bit PCM wav（实际 {width * 8}bit），请装 soundfile 或 ffmpeg"
        )
    count = len(frames) // 2
    raw = struct.unpack("<%dh" % count, frames[: count * 2])
    values = [v / 32768.0 for v in raw]
    if channels > 1:
        samples = [
            values[i : i + channels] for i in range(0, len(values) - channels + 1, channels)
        ]
        return samples, rate
    return [[v] for v in values], rate


def _read_with_ffmpeg(path: str, sample_rate: int = 0) -> Tuple[List[List[float]], int]:
    """让 ffmpeg 解成 16bit PCM 裸流再从管道读回来。"""
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        raise ConvertError(
            "这个格式要靠 ffmpeg 解码，但没在 PATH 里找到 ffmpeg（也装一下 soundfile 更省事）"
        )
    rate = sample_rate or 0
    args = [ffmpeg, "-v", "error", "-i", path, "-f", "s16le", "-acodec", "pcm_s16le"]
    if rate:
        args += ["-ar", str(rate)]
    args.append("-")
    proc = subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if proc.returncode != 0:
        raise ConvertError(
            "ffmpeg 解码失败：" + proc.stderr.decode("utf-8", "replace").strip()[:300]
        )
    if not rate:
        rate = _probe_rate(ffmpeg, path)
    count = len(proc.stdout) // 2
    values = struct.unpack("<%dh" % count, proc.stdout[: count * 2])
    return [[v / 32768.0] for v in values], rate


def _probe_rate(ffmpeg: str, path: str) -> int:
    """没有采样率时用 ffprobe 问一下（问不到就退回 22050）。"""
    ffprobe = shutil.which("ffprobe")
    if ffprobe:
        try:
            proc = subprocess.run(
                [ffprobe, "-v", "error", "-select_streams", "a:0",
                 "-show_entries", "stream=sample_rate", "-of", "csv=p=0", path],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            )
            rate = int(proc.stdout.decode("utf-8", "replace").strip().splitlines()[0])
            if rate > 0:
                return rate
        except Exception:
            pass
    return 22050


def decode(path: str) -> Tuple[List[List[float]], int, str]:
    """读成 [[ch0, ch1, ...], ...] + 采样率，第三个返回值是用了哪种解码器。"""
    if not os.path.isfile(path):
        raise ConvertError(f"找不到这个文件：{path}")
    if os.path.getsize(path) == 0:
        raise ConvertError("文件是空的")

    errors: List[str] = []
    try:
        samples, rate = _read_with_soundfile(path)
        return samples, rate, "soundfile"
    except ImportError:
        errors.append("没装 soundfile")
    except Exception as exc:  # noqa: BLE001 - 任何解码异常都往下试
        errors.append("soundfile: " + _describe(exc))

    if path.lower().endswith(WAV_EXTS):
        try:
            samples, rate = _read_with_wave(path)
            return samples, rate, "wave"
        except Exception as exc:  # noqa: BLE001
            errors.append("wave: " + _describe(exc))

    # 最后一张牌：系统里装了 ffmpeg 就什么格式都能解（m4a / aac / wma 全靠它）
    try:
        samples, rate = _read_with_ffmpeg(path)
        return samples, rate, "ffmpeg"
    except Exception as exc:  # noqa: BLE001
        errors.append("ffmpeg: " + _describe(exc))

    raise ConvertError("读不了这个音频：" + "；".join(errors))


def to_mono(samples: List[List[float]]) -> List[float]:
    """多声道取均值混成单声道。"""
    if not samples:
        return []
    channels = len(samples[0])
    if channels <= 1:
        return [ch[0] for ch in samples]
    return [sum(ch) / channels for ch in samples]


def convert(
    src: str,
    dst: str,
    sample_rate: Optional[int] = None,
    emit: Any = None,
) -> Dict[str, Any]:
    """把 src 转成 16bit PCM 单声道 wav，写到 dst。返回结果摘要。"""
    say = emit or _emit
    say("convert", 5.0, "正在读取 " + os.path.basename(src))
    samples, rate, decoder = decode(src)
    if not samples:
        raise ConvertError("这段音频里没有采样（可能只有容器头）")
    say("convert", 45.0, f"已读取 {len(samples) / max(rate, 1):.1f} 秒（{decoder}），正在混成单声道")

    mono = to_mono(samples)
    target = int(sample_rate or 0)
    if target > 0 and target != rate:
        mono = audio.resample(mono, rate, target)
        rate = target
        say("convert", 70.0, f"重采样到 {rate} Hz")
    else:
        say("convert", 70.0, "保持原采样率")

    os.makedirs(os.path.dirname(os.path.abspath(dst)) or ".", exist_ok=True)
    audio.write_wav(dst, mono, rate, mono=True)
    duration_ms = int(len(mono) / float(rate) * 1000) if rate else 0
    say("convert", 100.0, f"已写出 wav（{duration_ms / 1000:.1f} 秒）")
    return {
        "out": dst,
        "decoder": decoder,
        "sample_rate": rate,
        "duration_ms": duration_ms,
        "bytes": os.path.getsize(dst) if os.path.isfile(dst) else 0,
    }


def cmd_convert(args: Any) -> int:
    """命令行入口：`python -m tts_worker convert --in a.m4a --out b.wav`。"""
    try:
        data = convert(args.input, args.out, sample_rate=args.sample_rate or None)
    except Exception as exc:  # noqa: BLE001
        protocol.error(None, str(exc))
        return 1
    protocol.result(None, ok=True, **data)
    return 0


def main(argv: Optional[List[str]] = None) -> int:
    import argparse

    parser = argparse.ArgumentParser(prog="tts_worker.convert")
    parser.add_argument("--in", dest="input", required=True)
    parser.add_argument("--out", required=True)
    parser.add_argument("--sample-rate", type=int, default=0)
    return cmd_convert(parser.parse_args(argv))


if __name__ == "__main__":
    raise SystemExit(main())
