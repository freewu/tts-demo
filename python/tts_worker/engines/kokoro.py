"""Kokoro-82M 引擎（hexgrad/Kokoro-82M）。

Kokoro 是最适合「CPU 也能出声」的一档：82M 参数、24000 Hz，官方 PyPI 包就叫 `kokoro`，
加载方式既不是 transformers 也不是 coqui：

    from kokoro import KPipeline
    pipe = KPipeline(lang_code="z", repo_id="hexgrad/Kokoro-82M")   # z=中文 a=美英 b=英英
    for result in pipe(text, voice="zf_xiaoxiao", speed=1.0):
        result.audio  # torch.FloatTensor，24 kHz

几个坑：
* `KPipeline` 按**语言**缓存 G2P，所以音色换了语言就得换 pipeline（`zf_*` → `z`）；
* 中文 G2P 在 `misaki[zh]` 里（默认只装 `misaki[en]`），`pyproject.toml` 的 `kokoro`
  组把 `misaki[en,zh]` 一起装了；
* 权重目录由 `KModel` 自己用 `huggingface_hub` 拉，我们自己先 `snapshot()` 一遍，
  这样镜像 / 续传 / 进度条都走同一套，`HF_HOME` 也是同一个。
"""

from __future__ import annotations

from typing import Any, Dict, List, Optional

from .. import audio, hub_utils, protocol
from ..base import Config, Engine, EngineError

DEFAULT_REPO = "hexgrad/Kokoro-82M"
SAMPLE_RATE = 24000

# 音色前缀 → KPipeline 的 lang_code
VOICE_LANGS = {
    "a": "a",  # 美式英语
    "b": "b",  # 英式英语
    "z": "z",  # 中文
    "e": "e",  # 西班牙语
    "f": "f",  # 法语
    "h": "h",  # 印地语
    "i": "i",  # 意大利语
    "j": "j",  # 日语
    "p": "p",  # 葡萄牙语
}


def lang_of(voice: Optional[str]) -> str:
    """从音色 id 推 KPipeline 的 lang_code（`zf_xiaoxiao` → `z`）。"""
    picked = (voice or "").strip()
    if len(picked) >= 2 and picked[0].lower() in VOICE_LANGS:
        return VOICE_LANGS[picked[0].lower()]
    return "a"


class KokoroEngine(Engine):
    name = "kokoro"

    def __init__(self, cfg: Config) -> None:
        super().__init__(cfg)
        self.pipelines: Dict[str, Any] = {}
        self.sample_rate = int(cfg.sample_rate or 0) or SAMPLE_RATE
        self.repo = (cfg.repo or DEFAULT_REPO).strip()

    # ------------------------------------------------------------------
    # 下载
    # ------------------------------------------------------------------
    def prefetch(self) -> Dict[str, Any]:
        path = hub_utils.snapshot(self.repo, self.cfg.cache_dir, self.cfg.option)
        protocol.log(f"Kokoro 权重已就绪：{path}（{self._size_hint()}）")
        return {"path": path}

    @staticmethod
    def _size_hint() -> str:
        return "82M 参数，约 330 MiB，CPU 上就能实时"

    # ------------------------------------------------------------------
    # 加载
    # ------------------------------------------------------------------
    def load(self) -> Dict[str, Any]:
        try:
            from kokoro import KPipeline  # noqa: F401
        except Exception as exc:
            raise EngineError(
                "缺少 kokoro 包，请先准备 python 环境（UI: 准备环境 / just env-model kokoro-82m）：%s" % exc
            )

        # 只建默认音色的 pipeline（其余按需建，避免每个语言都加载一份模型）
        voices = self.voices()
        lang = lang_of(voices[0] if voices else None)
        self._pipeline(lang)
        device = str(self.cfg.option.get("device") or "auto")
        if device == "auto":
            device = "cuda" if self._cuda() else "cpu"
        protocol.log(
            f"Kokoro 已加载：repo={self.repo} 设备={device} 音色={', '.join(voices)}"
        )
        return {"voices": voices, "sample_rate": self.sample_rate}

    def _cuda(self) -> bool:
        try:
            import torch

            return bool(torch.cuda.is_available())
        except Exception:
            return False

    def _pipeline(self, lang: str) -> Any:
        if lang in self.pipelines:
            return self.pipelines[lang]
        from kokoro import KPipeline

        device = str(self.cfg.option.get("device") or "").strip()
        kwargs: Dict[str, Any] = {"repo_id": self.repo}
        if device and device != "auto":
            kwargs["device"] = device
        protocol.log(f"初始化 Kokoro pipeline：lang_code={lang} {kwargs}")
        pipe = KPipeline(lang_code=lang, **kwargs)
        self.pipelines[lang] = pipe
        return pipe

    def shutdown(self) -> None:
        self.pipelines.clear()

    # ------------------------------------------------------------------
    # 合成
    # ------------------------------------------------------------------
    def synthesize(
        self,
        text: str,
        voice: Optional[str],
        speed: float,
        out_path: str,
        extra: Optional[Dict[str, Any]] = None,
    ) -> Dict[str, Any]:
        voices = self.voices()
        picked = (voice or "").strip() or (voices[0] if voices else "af_heart")
        pipe = self._pipeline(lang_of(picked))
        rate = max(0.5, min(2.0, float(speed or 1.0)))

        chunks: List[Any] = []
        for result in pipe(text, voice=picked, speed=rate):
            chunk = getattr(result, "audio", None)
            if chunk is None:
                continue
            chunks.append(self._to_numpy(chunk))
        if not chunks:
            raise EngineError("Kokoro 没有产出音频：文本可能为空，或者音色和语言不匹配")

        data = self._concat(chunks)
        audio.write_wav(out_path, data, self.sample_rate)
        return {
            "audio_path": out_path,
            "sample_rate": self.sample_rate,
            "duration_ms": audio.duration_ms(data, self.sample_rate),
        }

    @staticmethod
    def _to_numpy(chunk: Any) -> Any:
        import numpy as np

        # kokoro 返回 torch.FloatTensor；CPU / CUDA 都要先 detach
        if hasattr(chunk, "detach"):
            chunk = chunk.detach().cpu().numpy()
        return np.asarray(chunk, dtype="float32").reshape(-1)

    @staticmethod
    def _concat(chunks: List[Any]) -> Any:
        import numpy as np

        if len(chunks) == 1:
            return chunks[0]
        return np.concatenate(chunks)


__all__ = ["KokoroEngine", "lang_of", "SAMPLE_RATE"]
