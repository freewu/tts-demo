"""Coqui TTS 引擎（XTTS-v2 / YourTTS 等）。

这些仓库的分发方式和 `transformers` 完全不一样：

* `coqui/XTTS-v2` 在 HuggingFace 上，但 `library_name=coqui`，权重是
  `model.pth` + `config.json` + `speakers_xtts.pth`，必须交给 `TTS` 包加载；
* `YourTTS` 根本没有 HF 仓库，coqui 官方只提供 GitHub release 的 zip，
  `TTS(model_name="tts_models/multilingual/multi-dataset/your_tts")`
  会自己去下（约 1.5 GiB，许可证 CC BY-NC-ND 4.0，不能商用）。

所以这里的分工是：
1. `prefetch()`：有 repo 就走我们自己的 HF 快照下载（镜像/续传/进度都复用）；
   没 repo 就让 coqui 自己去下 GitHub release。
2. `load()`：有本地目录就用 `model_path` + `config_path` 直接加载，
   否则用 `model_name` 让 coqui 从缓存里找。
3. `synthesize()`：`tts_to_file()`；音色可以是内置说话人名字，
   也可以是一个 wav 路径（零样本克隆）。
"""

from __future__ import annotations

import os
from typing import Any, Dict, List, Optional

from .. import audio, hub_utils, protocol
from ..base import Config, Engine, EngineError

# XTTS 系列支持的语言（coqui 用这套两字母代码）
XTTS_LANGS = [
    "en", "es", "fr", "de", "it", "pt", "pl", "tr", "ru", "nl", "cs",
    "ar", "zh-cn", "ja", "hu", "ko", "hi",
]

# 各模型默认的 coqui 模型名（没有 repo 时用它去 coqui 缓存里找）
COQUI_NAMES = {
    "xtts-v2": "tts_models/multilingual/multi-dataset/xtts_v2",
    "your-tts": "tts_models/multilingual/multi-dataset/your_tts",
}

# 加载时必须的文件名
CKPT_NAMES = ("model.pth", "best_model.pth", "checkpoint.pth")
CFG_NAMES = ("config.json", "config.yaml")
SPEAKER_NAMES = ("speakers_xtts.pth", "speakers.pth")


class CoquiEngine(Engine):
    name = "coqui"

    def __init__(self, cfg: Config) -> None:
        super().__init__(cfg)
        self.tts = None
        self.local_path: Optional[str] = None
        self.sample_rate = int(cfg.sample_rate or 0) or 24000
        self._voices: List[str] = []
        self._cloning = False
        self._langs: List[str] = []

    # ------------------------------------------------------------------
    # 下载
    # ------------------------------------------------------------------
    def prefetch(self) -> Dict[str, Any]:
        if not self.cfg.repo:
            # 交给 coqui 自己去下（GitHub release zip），只报一次粗粒度进度
            name = self._model_name()
            protocol.progress(
                "download", None, f"由 coqui-tts 下载权重（{name}，首次会比较久）"
            )
            self._new()
            self.tts = None  # 只为把权重拉下来，别一直占着内存
            protocol.progress("download", 100.0, "权重已就绪")
            return {"model_name": name, "files": 0, "structure": "coqui-release"}

        path = hub_utils.snapshot(self.cfg.repo, self.cfg.cache_dir, self.cfg.option)
        protocol.log(f"coqui 权重目录：{path}")
        missing = [n for n in (*CKPT_NAMES, *CFG_NAMES) if not _has(path, n)]
        if missing:
            raise EngineError(
                f"{self.cfg.repo} 里没找到 coqui 需要的关键文件（缺 {', '.join(missing)}），"
                "该仓库可能不是 coqui 格式。"
            )
        return {"local_path": path, "files": len(os.listdir(path)), "structure": "coqui"}

    # ------------------------------------------------------------------
    # 加载
    # ------------------------------------------------------------------
    def _new(self):
        """构造 coqui 的 TTS 实例。"""
        try:
            from TTS.api import TTS  # type: ignore
        except Exception as exc:
            raise EngineError(_import_error(exc))
        gpu = bool(self.cfg.option.get("gpu", False))
        name = self._model_name()

        if self.cfg.repo and not self.cfg.option.get("model_name"):
            self.local_path = self.local_path or hub_utils.snapshot(
                self.cfg.repo, self.cfg.cache_dir, self.cfg.option
            )
            ckpt = _first(self.local_path, CKPT_NAMES)
            conf = _first(self.local_path, CFG_NAMES)
            speakers = _first(self.local_path, SPEAKER_NAMES)
            if not ckpt or not conf:
                raise EngineError(f"{self.local_path} 里缺 model.pth / config.json")
            protocol.log(f"按路径加载 coqui 模型：{ckpt}")
            return TTS(
                model_name=None,
                model_path=ckpt,
                config_path=conf,
                speakers_file_path=speakers,
                progress_bar=True,
                gpu=gpu,
            )
        protocol.log(f"按模型名加载 coqui 模型：{name}")
        return TTS(model_name=name, progress_bar=True, gpu=gpu)

    def load(self) -> Dict[str, Any]:
        protocol.progress("load", 20, "加载 coqui 模型（第一次可能要下权重）")
        self.tts = self._new()
        self.sample_rate = self._detect_sample_rate()
        self._voices = self._detect_voices()
        self._langs = self._detect_languages()
        protocol.progress("load", 100, "模型就绪")
        protocol.log(
            f"coqui 就绪：sample_rate={self.sample_rate} / "
            f"speakers={len(self._voices)} / languages={len(self._langs)}"
        )
        return {
            "voices": self._voices,
            "sample_rate": self.sample_rate,
            "languages": self._langs,
            "model_name": self._model_name(),
            "local_path": self.local_path,
        }

    def _model_name(self) -> str:
        explicit = str(self.cfg.option.get("model_name") or "").strip()
        if explicit:
            return explicit
        return COQUI_NAMES.get(self.cfg.model_id, COQUI_NAMES["xtts-v2"])

    def _synth_model(self):
        synth = getattr(self.tts, "synthesizer", None)
        return getattr(synth, "tts_model", None)

    def _detect_sample_rate(self) -> int:
        model = self._synth_model()
        for attr in ("output_sample_rate", "sample_rate"):
            value = getattr(model, attr, None)
            if value:
                return int(value)
        cfg = getattr(model, "config", None)
        audio_out = getattr(cfg, "audio", None)
        for attr in ("output_sample_rate", "sample_rate"):
            value = getattr(audio_out, attr, None)
            if value:
                return int(value)
        return int(self.cfg.sample_rate or 0) or 24000

    def _detect_voices(self) -> List[str]:
        model = self._synth_model()
        manager = getattr(model, "speaker_manager", None)
        speakers = getattr(manager, "speakers", None)
        if isinstance(speakers, dict) and speakers:
            return list(speakers.keys())
        # 没有内置说话人（YourTTS）→ 只能零样本克隆
        self._cloning = True
        return self.voices()

    def _detect_languages(self) -> List[str]:
        model = self._synth_model()
        langs = getattr(model, "language_manager", None)
        names = getattr(langs, "name_to_id", None)
        if isinstance(names, dict) and names:
            return list(names.keys())
        return list(self.cfg.option.get("languages") or XTTS_LANGS)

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
        if self.tts is None:
            self.load()

        ref_audio, _ref_text = self.reference(extra)
        if ref_audio:
            # 请求里选了克隆音色：参考音频优先，忽略内置说话人
            speaker, speaker_wav = None, ref_audio
        else:
            speaker, speaker_wav = self._resolve_voice(voice)
        language = self._pick_language(text)
        kwargs: Dict[str, Any] = {"file_path": out_path, "text": text}
        if language:
            kwargs["language"] = language
        if speaker_wav:
            kwargs["speaker_wav"] = speaker_wav
        elif speaker:
            kwargs["speaker"] = speaker
        if self._supports_speed():
            kwargs["speed"] = float(speed or 1.0)

        protocol.progress("synth", 20, f"推理中（language={language} speaker={speaker or 'wav'}）")
        try:
            self.tts.tts_to_file(**kwargs)
        except Exception as exc:
            raise EngineError(
                f"coqui 合成失败：{exc}\n"
                "提示：XTTS 需要 language（zh-cn/en…）；YourTTS 这类模型必须给 "
                "speaker_wav（参考音频 wav 路径），可在模型 options 里配置。"
            )

        if abs(speed - 1.0) > 1e-3 and not self._supports_speed():
            # 模型自己不接受 speed → 后处理重采样
            samples = audio.read_wav(out_path)
            audio.write_wav(
                out_path,
                audio.adjust_speed(samples, self.sample_rate, speed),
                self.sample_rate,
            )
            protocol.log("语速调整使用线性重采样，音高会有轻微变化", "warn")

        protocol.progress("synth", 100, "完成")
        return {
            "audio_path": out_path,
            "sample_rate": self.sample_rate,
            "duration_ms": audio.wav_duration_ms(out_path),
            "meta": {
                "engine": self.name,
                "voice": voice,
                "speaker": speaker,
                "language": language,
                "cloning": bool(speaker_wav),
            },
        }

    def _resolve_voice(self, voice: Optional[str]):
        """音色既可以是内置说话人名，也可以是 wav 路径（零样本克隆）。"""
        candidate = (voice or "").strip()
        if candidate and candidate.lower().endswith((".wav", ".flac", ".mp3")) and os.path.isfile(candidate):
            return None, candidate
        if candidate.lower() in ("default", "", "none"):
            candidate = ""
        if candidate and candidate in self._voices:
            return candidate, None
        # 没指定 / 不认识 → 用 options 里配的参考音频，或第一个内置说话人
        fallback_wav = str(self.cfg.option.get("speaker_wav") or "").strip()
        if fallback_wav and os.path.isfile(fallback_wav):
            return None, fallback_wav
        if self._voices:
            return self._voices[0], None
        raise EngineError(
            f"模型 {self.cfg.model_name} 没有内置音色，请给一个参考音频："
            "模型 options.speaker_wav = \"C:/path/to/reference.wav\""
        )

    def _pick_language(self, text: str) -> str:
        want = str(self.cfg.option.get("language") or "").strip()
        if want:
            return want
        if "zh-cn" in self._langs and _has_cjk(text):
            return "zh-cn"
        if "en" in self._langs:
            return "en"
        return self._langs[0] if self._langs else ""

    def _supports_speed(self) -> bool:
        try:
            import inspect

            return "speed" in inspect.signature(self.tts.tts_to_file).parameters
        except Exception:
            return False


def _import_error(exc: Exception) -> str:
    """把 `import TTS` 的失败翻译成用户能动手的提示。

    coqui-tts 自己还不会改依赖表：torchaudio ≥ 2.9 时解码器在 torchcodec 里，
    没装就 `import TTS` 直接抛 ImportError（报错里能看到 torchcodec 这个词）。
    我们的 coqui extra 用的是 coqui-tts[codec]，重装就能把 torchcodec 补上。
    """
    text = str(exc)
    head = "缺少 coqui-tts，请先准备 python 环境（该模型需要 coqui extra）。"
    if "torchcodec" not in text.lower():
        return f"{head}原始错误: {text}"
    return (
        f"{head}原始错误: {text}\n"
        "提示：torch/torchaudio ≥2.9 起把音频解码交给了 torchcodec，"
        "装依赖时没装上它（或缺少 FFmpeg）。到「Python 环境」页点一下重新装依赖"
        "（会按 coqui-tts[codec] 补装 torchcodec），装完就不用改 torch 版本了。"
    )


def _has(root: str, name: str) -> bool:
    return os.path.isfile(os.path.join(root, name))


def _first(root: str, names) -> Optional[str]:
    for name in names:
        path = os.path.join(root, name)
        if os.path.isfile(path):
            return path
    return None


def _has_cjk(text: str) -> bool:
    return any("\u4e00" <= ch <= "\u9fff" for ch in text)
