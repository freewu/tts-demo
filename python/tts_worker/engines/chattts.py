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
  （`sample_audio_speaker`）。注意这是**两套不同的数据**：
    * `spk_emb`：`sample_random_speaker()` 采出来的 float16 一维向量，
      `Speaker.apply()` 用 `_decode()` 解；
    * `spk_smp`：`sample_audio_speaker(wav)` 从参考音频编出来的 prompt 编码
      （uint16 二维 + 4 字节形状头），`Speaker.decode_prompt()` 解，配套 `txt_smp`。
  两者都是一串 base16384 文本、长度也接近，塞错了就是
  `lzma.LZMAError: Corrupt input data`（以前把参考音频的结果塞进 `spk_emb`，克隆必然炸）。
  所以这里的「音色」支持三种写法：`random`（默认，每次随机）、一段 spk_emb/spk_smp
  字符串（解码器试出来是哪一种）、或者一个本地 wav 路径（按 spk_smp 走）；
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

# 克隆时参考音频最多取前几秒。ChatTTS 的 prompt 编码越长，gpt 越容易在第一步就吐
# eos（= 空音频）：同一段人声实测 3 秒能出声，6 秒直接空。
CLONE_SECONDS = 3.0


def build_infer_params(
    kind: str, data: str, ref_text: Optional[str], options: Dict[str, Any]
) -> Dict[str, Any]:
    """组装 `InferCodeParams` 的字段（抽出来是为了能单独测）。

    `spk_emb` 和 `spk_smp` 是**互斥**的两套格式，塞错一个就是
    `lzma.LZMAError: Corrupt input data`（见模块 docstring）。
    """
    params: Dict[str, Any] = {
        "temperature": float(options.get("temperature", 0.3)),
        "repetition_penalty": float(options.get("repetition_penalty", 1.05)),
        # ChatTTS 的「空结果就重生成」是**没有上限的自我递归**（gpt.generate 里
        # i == 0 就遇到 eos 时直接再调自己），实测能转十六分钟然后 RecursionError。
        # 关掉它，由我们自己判空并报一句人话。
        "ensure_non_empty": False,
    }
    if kind == "emb":
        params["prompt"] = str(options.get("prompt") or "[speed_5]")
        params["spk_emb"] = data
        return params
    # 克隆路径**不要**带 [speed_5] 这类 prompt：它跟音频 prompt 打架。
    # 实测同一段 3 秒参考音频，带 prompt 只出 0.2 秒且几乎静音，不带能出 0.7 秒。
    params["prompt"] = str(options.get("clone_prompt") or "")
    # spk_smp 配 txt_smp：告诉模型这段 prompt 编码对应哪句话
    params["spk_smp"] = data
    text = (ref_text or "").strip()
    if text:
        params["txt_smp"] = text
    return params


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
        self.spk_emb = self.chat.sample_random_speaker()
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
    def _resolve_voice(self, voice: Optional[str]) -> tuple[str, str]:
        """把音色参数变成 `(格式, 数据)`，格式是 `emb` 或 `smp`。"""
        picked = (voice or "").strip()
        if picked.lower() in RANDOM_VOICES:
            if self.spk_emb:
                return "emb", self.spk_emb
            emb = self.chat.sample_random_speaker()
            protocol.log("ChatTTS 随机采样了一个音色（每次启动都会换）")
            return "emb", emb
        if os.path.isfile(picked):
            return "smp", self._audio_speaker(picked)
        # 看起来像 base16384 的 spk_emb / spk_smp（都比一句话长得多）
        if len(picked) > 64:
            return self._classify(picked), picked
        raise EngineError(
            f"ChatTTS 认不出音色 `{picked}`：请填 random、一段 spk_emb 字符串，或一个参考 wav 的完整路径"
        )

    def _classify(self, data: str) -> str:
        """判断这段字符串是 `spk_emb` 还是 `spk_smp`。

        两种格式都是一串 base16384 文本，光看长度分不出来（随机音色的 emb 几十个字符，
        短音频的 smp 也差不多），唯一可靠的办法是拿 ChatTTS 自己的解码器试一下。
        """
        speaker = getattr(self.chat, "speaker", None)
        for kind, name in (("emb", "_decode"), ("smp", "decode_prompt")):
            decode = getattr(speaker, name, None)
            if decode is None:
                continue
            try:
                decode(data)
            except Exception:
                continue
            return kind
        raise EngineError(
            "这段音色数据两种格式都对不上（spk_emb / spk_smp），"
            "填 random 或者用参考音频重新采样一次"
        )

    def _audio_speaker(self, path: str) -> str:
        """参考音频 → `spk_smp`（prompt 编码，喂给 `InferCodeParams.spk_smp`）。"""
        import numpy as np

        samples = np.asarray(audio.read_wav(path), dtype="float32")
        limit = int(CLONE_SECONDS * self.sample_rate)
        if len(samples) > limit:
            samples = samples[:limit]
            protocol.log(
                f"参考音频截到前 {CLONE_SECONDS:g} 秒再编码"
                "（ChatTTS 的 prompt 越长越容易生成空音频）"
            )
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

        ref_audio, ref_text = self.reference(extra)
        if ref_audio:
            # 请求里选了克隆音色 → 从参考音频编出 spk_smp（不是 spk_emb！）
            kind, spk = "smp", self._audio_speaker(ref_audio)
        else:
            kind, spk = self._resolve_voice(voice)
        infer = ChatTTS.Chat.InferCodeParams(
            **build_infer_params(kind, spk, ref_text, self.cfg.option)
        )
        refine = ChatTTS.Chat.RefineTextParams(
            prompt=str(self.cfg.option.get("refine_prompt") or ""),
        )

        protocol.progress("synth", 10, "ChatTTS 推理中…")
        try:
            wavs = self.chat.infer(
                [text],
                params_infer_code=infer,
                params_refine_text=refine,
                skip_refine_text=bool(self.cfg.option.get("skip_refine_text", False)),
            )
        except (ValueError, RecursionError) as exc:
            # ChatTTS 生成不出声音时，要么 np.concatenate([]) 抛 ValueError，
            # 要么自己重试到递归爆掉。两种都翻译成一句用户能行动的话。
            raise EngineError(self._silent_hint(kind, exc)) from exc
        if not wavs:
            raise EngineError(self._silent_hint(kind, None))

        data = self._to_numpy(wavs[0])
        # 峰值用 Python 迭代算（不走 numpy），这样引擎逻辑在没装 numpy 的单测里也能跑
        peak = max((abs(float(v)) for v in data), default=0.0)
        if len(data) == 0 or peak < 1e-4:
            raise EngineError(self._silent_hint(kind, None))
        # 克隆路径出来的声音常常只有 0.07 的峰值（听得见但很小），拉回正常音量
        if peak < 0.5:
            data = data * (0.9 / peak)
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
    def _silent_hint(kind: str, exc: Optional[BaseException]) -> str:
        """生成不出声音时该告诉用户什么（比 RecursionError 有用）。"""
        tail = f"（{type(exc).__name__}: {exc}）" if exc is not None else ""
        if kind == "smp":
            return (
                "ChatTTS 用这段参考音频没生成出声音"
                f"{tail}。换一段 3~10 秒、干净的单人说话音频再试，"
                "或者把音色切回 random"
            )
        return (
            f"ChatTTS 这次没生成出声音{tail}。把文本改短一点再试，"
            "或者换一段参考音频"
        )

    @staticmethod
    def _to_numpy(chunk: Any) -> Any:
        import numpy as np

        if hasattr(chunk, "detach"):
            chunk = chunk.detach().cpu().numpy()
        return np.asarray(chunk, dtype="float32").reshape(-1)


__all__ = ["ChatTTSEngine", "SAMPLE_RATE", "build_infer_params"]
