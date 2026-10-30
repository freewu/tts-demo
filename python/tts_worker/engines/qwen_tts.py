"""Qwen3-TTS 引擎（Qwen/Qwen3-TTS-*，官方包 `qwen-tts`）。

权重是标准的 transformers 结构，但 **模型类型 `qwen3_tts` 只有 `qwen-tts` 包注册**：
它 `from_pretrained` 时会顺手 `AutoConfig.register("qwen3_tts", ...)`，
所以裸 `AutoModel` 是加载不了的，必须走这个包：

    from qwen_tts import Qwen3TTSModel
    model = Qwen3TTSModel.from_pretrained(dir_or_repo, device_map="cuda:0", dtype=torch.bfloat16)

官方一共三种玩法，对应三个仓库（本引擎按仓库名自动选）：

| 仓库 | 方法 | 音色来自 |
| --- | --- | --- |
| `...-VoiceDesign` | `generate_voice_design(text, instruct)` | 一句话音色描述 |
| `...-CustomVoice` | `generate_custom_voice(text, speaker, instruct)` | 内置说话人（如 `Vivian`） |
| `...-Base` | `generate_voice_clone(text, ref_audio, ref_text)` | 参考音频（零样本克隆） |

返回 `(wavs, sample_rate)`，`wavs` 是 numpy float32 列表。
"""

from __future__ import annotations

import json
import os
from typing import Any, Dict, List, Optional, Tuple

from .. import audio, hub_utils, protocol
from ..base import Config, Engine, EngineError

DEFAULT_REPO = "Qwen/Qwen3-TTS-12Hz-1.7B-VoiceDesign"
SAMPLE_RATE = 24000

# 仓库/目录名里出现这些词就说明是哪个变体
MODE_HINTS = (
    ("voicedesign", "design"),
    ("customvoice", "custom"),
    ("base", "clone"),
)


def mode_of(name: str) -> str:
    """从仓库名或目录名推模型变体：design / custom / clone。"""
    lowered = (name or "").lower()
    for needle, mode in MODE_HINTS:
        if needle in lowered:
            return mode
    return "clone"


class QwenTTSEngine(Engine):
    name = "qwen-tts"

    def __init__(self, cfg: Config) -> None:
        super().__init__(cfg)
        self.model: Any = None
        self.snapshot_dir: Optional[str] = None
        self.sample_rate = int(cfg.sample_rate or 0) or SAMPLE_RATE
        self.repo = (cfg.repo or DEFAULT_REPO).strip()
        self.mode = mode_of(self.repo)

    # ------------------------------------------------------------------
    # 下载
    # ------------------------------------------------------------------
    def prefetch(self) -> Dict[str, Any]:
        path = hub_utils.snapshot(self.repo, self.cfg.cache_dir, self.cfg.option)
        protocol.log(f"Qwen3-TTS 权重已就绪：{path}（变体 = {self.mode}）")
        return {"path": path, "mode": self.mode}

    # ------------------------------------------------------------------
    # 加载
    # ------------------------------------------------------------------
    def load(self) -> Dict[str, Any]:
        try:
            from qwen_tts import Qwen3TTSModel
        except Exception as exc:
            raise EngineError(
                "缺少 qwen-tts 包，请先准备 python 环境（UI: 准备环境 / just env-model qwen3-tts）：%s"
                % exc
            )

        path = self._weights_dir()
        self.mode = mode_of(self._mode_source(path))
        device = self._device()
        kwargs: Dict[str, Any] = {"device_map": device}
        dtype = self._dtype(device)
        if dtype is not None:
            kwargs["dtype"] = dtype
        attn = str(self.cfg.option.get("attn_implementation") or "").strip()
        if attn:
            kwargs["attn_implementation"] = attn

        protocol.log(f"加载 Qwen3-TTS：{path} 变体={self.mode} {kwargs}")
        self.model = self._from_pretrained(Qwen3TTSModel, path, kwargs)

        voices = self.voices()
        note = "（克隆模式要配 options.ref_audio + options.ref_text）" if self.mode == "clone" else ""
        protocol.log(f"Qwen3-TTS 已加载：变体={self.mode} 设备={device}{note}")
        return {"voices": voices, "sample_rate": self.sample_rate, "mode": self.mode}

    def _from_pretrained(self, cls: Any, path: str, kwargs: Dict[str, Any]) -> Any:
        """`from_pretrained` 的参数在不同版本里不完全一致，逐个降级重试。

        先带全参数（device_map + dtype + attn_implementation），
        不认某个参数就一层层去掉，最后退回「什么都不传」——总比直接报
        `unexpected keyword argument` 让用户以为模型坏了强。
        """
        attempts: List[Dict[str, Any]] = [kwargs]
        # 先试「少一个参数」：最常见的差异是 attn_implementation / dtype 不被接受
        for drop in ("attn_implementation", "dtype", "device_map"):
            candidate = {k: v for k, v in kwargs.items() if k != drop}
            if candidate not in attempts:
                attempts.append(candidate)
        # 再试「只要一个」：保 device_map（放错设备会 OOM），其次 dtype
        for keep in ("device_map", "dtype"):
            if keep in kwargs:
                candidate = {keep: kwargs[keep]}
                if candidate not in attempts:
                    attempts.append(candidate)
        # 最后什么都不传（让包自己决定）
        if {} not in attempts:
            attempts.append({})
        last: Optional[Exception] = None
        for attempt in attempts:
            try:
                return cls.from_pretrained(path, **attempt)
            except TypeError as exc:  # 参数不被接受
                last = exc
                protocol.log(f"Qwen3-TTS 用参数 {sorted(attempt)} 加载被拒（{exc}），换一组重试", "warn")
                continue
            except Exception as exc:
                raise EngineError(f"Qwen3-TTS 加载失败（变体 {self.mode}）：{exc}") from exc
        raise EngineError(f"Qwen3-TTS 加载失败（变体 {self.mode}）：{last}")

    def _weights_dir(self) -> str:
        if self.snapshot_dir and os.path.isdir(self.snapshot_dir):
            return self.snapshot_dir
        path = hub_utils.snapshot(self.repo, self.cfg.cache_dir, self.cfg.option)
        self.snapshot_dir = path
        return path

    def _mode_source(self, path: str) -> str:
        """仓库名优先；本地目录（options.local_dir）就看 config.json 里的 name_or_path。"""
        if self.repo:
            return self.repo
        cfg_path = os.path.join(path, "config.json")
        try:
            with open(cfg_path, "r", encoding="utf8") as fh:
                return str(json.load(fh).get("name_or_path") or path)
        except Exception:
            return path

    def _device(self) -> str:
        picked = str(self.cfg.option.get("device") or "auto").strip()
        try:
            import torch
        except Exception:
            return "cpu"
        if picked in ("", "auto"):
            if torch.cuda.is_available():
                return "cuda:0"
            mps = getattr(torch.backends, "mps", None)
            if mps is not None and mps.is_available():
                return "mps"
            return "cpu"
        if picked.startswith("cuda") and not torch.cuda.is_available():
            raise EngineError(
                "配置里要求 device=cuda，但这台机器的 torch 看不到 CUDA；"
                "要么换 GPU，要么把 device 改成 cpu（会很慢）"
            )
        return picked

    def _dtype(self, device: str) -> Any:
        import torch

        picked = str(self.cfg.option.get("dtype") or "auto").strip().lower()
        table = {
            "float32": torch.float32,
            "fp32": torch.float32,
            "float16": torch.float16,
            "fp16": torch.float16,
            "bfloat16": torch.bfloat16,
            "bf16": torch.bfloat16,
        }
        if picked in table:
            return table[picked]
        # auto：GPU 上用 bf16（官方推荐），CPU 上退回 float32 最稳
        return torch.bfloat16 if device.startswith("cuda") else torch.float32

    def shutdown(self) -> None:
        self.model = None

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
        if self.model is None:
            raise EngineError("Qwen3-TTS 还没加载")
        language = self._language()
        picked = (voice or "").strip()

        protocol.progress("synth", 10, f"Qwen3-TTS 推理中（{self.mode}）…")
        if self.mode == "design":
            wavs, rate = self.model.generate_voice_design(
                text=text, instruct=picked or self._instruction_hint(), language=language
            )
        elif self.mode == "custom":
            speaker = str(self.cfg.option.get("speaker") or "").strip() or picked
            if not speaker:
                raise EngineError(
                    "CustomVoice 变体要指定内置说话人：在音色里填 Vivian 这样的名字，"
                    '或者配 [models.options] speaker = "Vivian"'
                )
            instruct = str(self.cfg.option.get("instruction") or "").strip() or None
            wavs, rate = self.model.generate_custom_voice(
                text=text, speaker=speaker, instruct=instruct, language=language
            )
        else:
            # 请求里选的克隆音色优先于 options 里写死的
            ref_audio, ref_text = self.reference(extra)
            if not ref_audio:
                ref_audio, ref_text = self._reference()
            elif not ref_text:
                ref_text = str(self.cfg.option.get("ref_text") or "").strip() or None
            wavs, rate = self.model.generate_voice_clone(
                text=text, ref_audio=ref_audio, ref_text=ref_text, language=language
            )

        if not wavs:
            raise EngineError("Qwen3-TTS 没有产出音频")
        data = self._to_numpy(wavs[0])
        rate = int(rate or self.sample_rate)
        self.sample_rate = rate
        speed = max(0.5, min(2.0, float(speed or 1.0)))
        if abs(speed - 1.0) > 1e-3:
            import numpy as np

            data = np.asarray(audio.adjust_speed(data, rate, speed), dtype="float32")
        audio.write_wav(out_path, data, rate)
        return {
            "audio_path": out_path,
            "sample_rate": rate,
            "duration_ms": audio.duration_ms(data, rate),
        }

    def _language(self) -> Optional[str]:
        picked = str(self.cfg.option.get("language") or "").strip()
        return picked or None  # None = 官方默认 "Auto"

    def _instruction_hint(self) -> str:
        hint = str(self.cfg.option.get("instruction") or "").strip()
        if hint:
            return hint
        raise EngineError(
            "VoiceDesign 变体需要一句音色描述：在音色里填「温柔的女声，语速偏慢」，"
            '或者配 [models.options] instruction = "..."'
        )

    def _reference(self) -> Tuple[str, Optional[str]]:
        ref_audio = str(self.cfg.option.get("ref_audio") or "").strip()
        ref_text = str(self.cfg.option.get("ref_text") or "").strip()
        if not ref_audio:
            raise EngineError(
                "Base 变体是零样本克隆，必须给参考音频："
                "在「克隆音色」里上传一段 wav，"
                '或者配 [models.options] ref_audio = "D:/ref.wav"（可选 ref_text 提高相似度）'
            )
        if not os.path.isfile(ref_audio):
            raise EngineError(f"参考音频不存在: {ref_audio}")
        return ref_audio, (ref_text or None)

    @staticmethod
    def _to_numpy(chunk: Any) -> Any:
        import numpy as np

        if hasattr(chunk, "detach"):
            chunk = chunk.detach().cpu().numpy()
        return np.asarray(chunk, dtype="float32").reshape(-1)


__all__ = ["QwenTTSEngine", "mode_of", "SAMPLE_RATE"]
