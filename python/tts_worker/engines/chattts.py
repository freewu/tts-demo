"""ChatTTS 引擎（2Noise/ChatTTS）。

ChatTTS 是「对话口语」向的模型，官方 PyPI 包名就是 `ChatTTS`：

    import ChatTTS
    chat = ChatTTS.Chat()
    chat.load(source="local", custom_path="<权重目录>", compile=False)
    spk = chat.sample_random_speaker()          # 随机音色的嵌入向量（字符串）
    wavs = chat.infer([text], params_infer_code=ChatTTS.Chat.InferCodeParams(spk_emb=spk))

几个坑：
* `load()` 会校验 `asset/` 下的文件 sha256，`source="local"` + `custom_path=<快照目录>`
  正好能用我们下载好的 HF 快照，不会重复下载；
* 音色没有「名字」，只能随机采样一个 `spk_emb`，或者用一段参考音频编码
  （`sample_audio_speaker`）。所以这里的「音色」支持三种写法：
  `random`（默认，每次随机）、一段 spk_emb 字符串、或者一个本地 wav 路径；
* 语速靠 `params_infer_code.prompt` 里的 `[speed_5]` 之类控制，
  我们统一用 `audio.adjust_speed` 重采样，行为跟别的引擎一致。
"""

from __future__ import annotations

import os
from typing import Any, Dict, List, Optional

from .. import audio, hub_utils, protocol
from ..base import Config, Engine, EngineError

DEFAULT_REPO = "2Noise/ChatTTS"
SAMPLE_RATE = 24000

# 这些写法都表示「随机音色」
RANDOM_VOICES = {"", "random", "default", "auto", "none"}


class ChatTTSEngine(Engine):
    name = "chattts"

    def __init__(self, cfg: Config) -> None:
        super().__init__(cfg)
        self.chat: Any = None
        self.snapshot_dir: Optional[str] = None
        self.spk_emb: Optional[str] = None
        self.sample_rate = int(cfg.sample_rate or 0) or SAMPLE_RATE
        self.repo = (cfg.repo or DEFAULT_REPO).strip()

    # ------------------------------------------------------------------
    # 下载
    # ------------------------------------------------------------------
    def prefetch(self) -> Dict[str, Any]:
        path = hub_utils.snapshot(self.repo, self.cfg.cache_dir, self.cfg.option)
        if not os.path.isdir(os.path.join(path, "asset")):
            raise EngineError(
                f"快照里没有 asset/ 目录（{path}），ChatTTS 的权重结构变了，"
                "请检查 repo 配置或查看日志里的文件清单"
            )
        protocol.log(f"ChatTTS 权重已就绪：{path}（约 1.2 GiB，CPU 上偏慢但能用）")
        return {"path": path}

    # ------------------------------------------------------------------
    # 加载
    # ------------------------------------------------------------------
    def load(self) -> Dict[str, Any]:
        try:
            import ChatTTS
        except Exception as exc:
            raise EngineError(
                "缺少 ChatTTS 包，请先准备 python 环境（UI: 准备环境 / just env-model chattts）：%s"
                % exc
            )

        path = self._weights_dir()
        chat = ChatTTS.Chat()
        device = str(self.cfg.option.get("device") or "").strip()
        kwargs: Dict[str, Any] = {"source": "local", "custom_path": path, "compile": False}
        if device and device != "auto":
            import torch

            kwargs["device"] = torch.device(device)
        protocol.log(f"加载 ChatTTS：source=local custom_path={path}")
        if not chat.load(**kwargs):
            raise EngineError(f"ChatTTS 加载失败：{path} 里的 asset 不完整，重新点一次「下载」试试")

        self.chat = chat
        self.spk_emb = self._resolve_voice(None)
        protocol.log("ChatTTS 已加载：音色用随机采样嵌入（可在音色里填 spk_emb 或参考 wav 路径固定）")
        return {"voices": self.voices(), "sample_rate": self.sample_rate}

    def _weights_dir(self) -> str:
        """优先用已下载的快照；没有就地补下载。"""
        if self.snapshot_dir and os.path.isdir(self.snapshot_dir):
            return self.snapshot_dir
        options = dict(self.cfg.option)
        path = hub_utils.snapshot(self.repo, self.cfg.cache_dir, options)
        self.snapshot_dir = path
        return path

    def shutdown(self) -> None:
        self.chat = None

    # ------------------------------------------------------------------
    # 音色
    # ------------------------------------------------------------------
    def _resolve_voice(self, voice: Optional[str]) -> str:
        """把音色参数变成 chat 要的 spk_emb 字符串。"""
        picked = (voice or "").strip()
        if picked.lower() in RANDOM_VOICES:
            if self.spk_emb:
                return self.spk_emb
            emb = self.chat.sample_random_speaker()
            protocol.log("ChatTTS 随机采样了一个音色（每次启动都会换）")
            return emb
        if os.path.isfile(picked):
            return self._voice_from_audio(picked)
        # 看起来像 base64 的 spk_emb（随机采样出来的那种字符串）
        if len(picked) > 64:
            return picked
        raise EngineError(
            f"ChatTTS 认不出音色 `{picked}`：请填 random、一段 spk_emb 字符串，或一个参考 wav 的完整路径"
        )

    def _voice_from_audio(self, path: str) -> str:
        # read_wav 只返回样本（16bit PCM 或 soundfile 解码），ChatTTS 内部按 24 kHz 处理
        import numpy as np

        samples = np.asarray(audio.read_wav(path), dtype="float32")
        protocol.log(f"用参考音频克隆音色：{path}")
        return self.chat.sample_audio_speaker(samples)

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
        if self.chat is None:
            raise EngineError("ChatTTS 还没加载")
        import ChatTTS

        ref_audio, _ref_text = self.reference(extra)
        if ref_audio:
            # 请求里选了克隆音色 → 用这段参考音频编出 spk_emb
            spk = self._voice_from_audio(ref_audio)
        else:
            spk = self._resolve_voice(voice)
        infer = ChatTTS.Chat.InferCodeParams(
            spk_emb=spk,
            temperature=float(self.cfg.option.get("temperature", 0.3)),
            repetition_penalty=float(self.cfg.option.get("repetition_penalty", 1.05)),
            prompt=str(self.cfg.option.get("prompt") or "[speed_5]"),
        )
        refine = ChatTTS.Chat.RefineTextParams(
            prompt=str(self.cfg.option.get("refine_prompt") or ""),
        )

        protocol.progress("synth", 10, "ChatTTS 推理中…")
        wavs = self.chat.infer(
            [text],
            params_infer_code=infer,
            params_refine_text=refine,
            skip_refine_text=bool(self.cfg.option.get("skip_refine_text", False)),
        )
        if not wavs:
            raise EngineError("ChatTTS 没有产出音频")

        data = self._to_numpy(wavs[0])
        rate = max(0.5, min(2.0, float(speed or 1.0)))
        if abs(rate - 1.0) > 1e-3:
            import numpy as np

            data = np.asarray(audio.adjust_speed(data, self.sample_rate, rate), dtype="float32")
        audio.write_wav(out_path, data, self.sample_rate)
        return {
            "audio_path": out_path,
            "sample_rate": self.sample_rate,
            "duration_ms": audio.duration_ms(data, self.sample_rate),
        }

    @staticmethod
    def _to_numpy(chunk: Any) -> Any:
        import numpy as np

        if hasattr(chunk, "detach"):
            chunk = chunk.detach().cpu().numpy()
        return np.asarray(chunk, dtype="float32").reshape(-1)


__all__ = ["ChatTTSEngine", "SAMPLE_RATE"]
