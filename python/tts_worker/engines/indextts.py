"""IndexTTS 2 引擎：跑「官方仓库源码 + 官方权重」。

为什么这个引擎长得跟别人不一样：

* 依赖钉死（python <3.12 / torch==2.8.* / transformers==4.52.1），所以它跑在
  自己的 venv（`$TTS_HOME/venvs/indextts2`）里，由 Go 侧的环境组机制保证互斥；
* 不能 `pip install indextts`（PyPI 上没有这个包），得把官方仓库源码放到
  `$TTS_HOME/runtime/index-tts`，再用 `pip install -e` 装进那个 venv；
* 权重是 `IndexTeam/IndexTTS-2` 的**扁平发布格式**（config.yaml + gpt.pth +
  s2mel.pth + bpe.model + wav2vec2bert_stats.pt + qwen0.6bemo4-merge/），
  直接当 `model_dir` 用，不需要拼 `checkpoints/` 这种目录层级。

所以这里只做两件事：找到源码 / 找到权重，然后把 `IndexTTS2(...)` 交出去。
"""

from __future__ import annotations

import os
import sys
from typing import Any, Dict, List, Optional

from .. import audio, hub_utils, protocol
from ..base import Config, Engine, EngineError

# 官方权重目录里必须有的东西（HF 上 IndexTeam/IndexTTS-2 就是这个布局）
REQUIRED_FILES = (
    "config.yaml",
    "gpt.pth",
    "s2mel.pth",
    "bpe.model",
    "wav2vec2bert_stats.pt",
)
REQUIRED_DIRS = ("qwen0.6bemo4-merge",)

# 小于这个体积的 .pth/.pt/.safetensors 基本只能是 Git LFS 指针（真文件都是几百 MB）
POINTER_BYTES = 10 * 1024

DEFAULT_SOURCE = os.path.join("runtime", "index-tts")
REPO_URL = "https://github.com/index-tts/index-tts"


class IndexTTSEngine(Engine):
    """IndexTTS 2（零样本克隆 + 情感控制）。"""

    name = "indextts"

    def __init__(self, cfg: Config) -> None:
        super().__init__(cfg)
        self.model = None
        self._weight_dir: Optional[str] = None

    # --- 位置 -------------------------------------------------------
    def source_dir(self) -> str:
        """官方仓库源码目录：`TTS_INDEXTTS_SRC` > options.source_dir > $TTS_HOME/runtime/index-tts。"""
        explicit = str(
            os.environ.get("TTS_INDEXTTS_SRC") or self.cfg.option.get("source_dir") or ""
        ).strip()
        if explicit:
            return os.path.abspath(os.path.expanduser(explicit))
        home = str(os.environ.get("TTS_HOME") or "").strip()
        if home:
            return os.path.join(home, DEFAULT_SOURCE)
        return ""

    def _ensure_source(self) -> str:
        """确认官方源码在本地（缺了给人话，不要甩 ImportError）。"""
        src = self.source_dir()
        marker = os.path.join(src, "indextts", "infer_v2.py") if src else ""
        if src and os.path.isfile(marker):
            return src
        where = src or "（没设 TTS_HOME，也找不到默认可选目录）"
        raise EngineError(
            "IndexTTS 2 要跑官方 index-tts 的源码，但 "
            f"{where} 里没有 indextts/infer_v2.py。\n"
            "在模型页点「下载」会自动把官方源码放到这里；也可以手工：\n"
            f"  git clone {REPO_URL} {src or '<数据目录>/runtime/index-tts'}"
        )

    # --- 权重 -------------------------------------------------------
    def _weights(self) -> str:
        if self._weight_dir:
            return self._weight_dir
        if not self.cfg.repo:
            raise EngineError("模型清单里没有 repo，没法下载 IndexTTS 2 权重")
        path = hub_utils.snapshot(self.cfg.repo, self.cfg.cache_dir, dict(self.cfg.option or {}))
        problems = _layout_problems(path)
        if problems:
            raise EngineError(
                "IndexTTS 2 的权重不完整（" + path + "）：" + "；".join(problems)
            )
        self._weight_dir = path
        return path

    # --- 生命周期 ---------------------------------------------------
    def prefetch(self) -> Dict[str, Any]:
        src = self._ensure_source()
        path = self._weights()
        protocol.log(f"IndexTTS 2 就绪：源码 {src}，权重 {path}")
        return {"source": src, "weights": path}

    def load(self) -> Dict[str, Any]:
        src = self._ensure_source()
        weights = self._weights()
        if src not in sys.path:
            sys.path.insert(0, src)
        try:
            from indextts.infer_v2 import IndexTTS2  # type: ignore
        except Exception as exc:
            raise EngineError(
                f"导入 indextts 失败（{src}）：{type(exc).__name__}: {exc}\n"
                "IndexTTS 2 的依赖要装在它自己的 venv 里：到「Python 环境」页激活"
                "「IndexTTS 2 专用环境」，再回模型页点「下载」。"
            )

        device = str(self.cfg.option.get("device") or "").strip() or None
        fp16 = bool(self.cfg.option.get("fp16") or False)
        protocol.progress("load", 10, "加载 IndexTTS 2（CPU 上第一次要几分钟，别急）")
        try:
            self.model = IndexTTS2(
                cfg_path=os.path.join(weights, "config.yaml"),
                model_dir=weights,
                use_fp16=fp16,
                device=device,
            )
        except Exception as exc:
            raise EngineError(f"IndexTTS 2 加载失败：{type(exc).__name__}: {exc}")
        protocol.progress("load", 100, "IndexTTS 2 已加载")
        return {
            "source": src,
            "weights": weights,
            "device": getattr(self.model, "device", device or "auto"),
            "voices": self.voices(),
        }

    def shutdown(self) -> None:
        self.model = None

    # --- 合成 -------------------------------------------------------
    def synthesize(
        self,
        text: str,
        voice: Optional[str],
        speed: float,
        out_path: str,
        extra: Optional[Dict[str, Any]] = None,
    ) -> Dict[str, Any]:
        if self.model is None:
            self.load()

        # IndexTTS 2 只有零样本克隆：没有内置说话人，必须给参考音频
        ref, _ref_text = self.reference(extra)
        if not ref:
            raise EngineError(
                "IndexTTS 2 必须给一段参考音频（它的音色全靠零样本克隆）："
                "在合成页选一个克隆音色，或上传一段 3~10 秒的干净录音"
            )

        extra = extra or {}
        emo_text = str(extra.get("emo_text") or "").strip() or None
        emo_audio = str(extra.get("emo_audio") or "").strip() or None
        if emo_audio and not os.path.isfile(emo_audio):
            raise EngineError(f"情感参考音频不存在：{emo_audio}")
        try:
            alpha = float(extra.get("emo_alpha") or 1.0)
        except (TypeError, ValueError):
            alpha = 1.0

        if abs(float(speed or 1.0) - 1.0) > 1e-3:
            protocol.log("IndexTTS 2 不吃语速参数，这次按原速合成（要变速可在输出后再处理）", "warn")

        kwargs: Dict[str, Any] = {
            "spk_audio_prompt": ref,
            "text": text,
            "output_path": out_path,
            "emo_alpha": alpha,
        }
        if emo_audio:
            kwargs["emo_audio_prompt"] = emo_audio
        if emo_text:
            kwargs["use_emo_text"] = True
            kwargs["emo_text"] = emo_text

        protocol.progress("synth", 20, "IndexTTS 2 推理中…")
        try:
            self.model.infer(**kwargs)
        except Exception as exc:
            raise EngineError(f"IndexTTS 2 合成失败：{type(exc).__name__}: {exc}")
        if not os.path.isfile(out_path):
            raise EngineError("IndexTTS 2 跑完了但没有写出音频文件（看看日志里有没有报错）")

        samples = audio.read_wav(out_path)
        protocol.progress("synth", 100, "完成")
        return {
            "audio_path": out_path,
            "sample_rate": int(self.cfg.sample_rate or 22050),
            "duration_ms": audio.duration_ms(samples, int(self.cfg.sample_rate or 22050)),
        }


def _layout_problems(path: str) -> List[str]:
    """检查权重目录：缺文件 / LFS 指针 / 目录没下全，各给人话。"""
    problems: List[str] = []
    if not path or not os.path.isdir(path):
        return [f"目录不存在：{path}"]

    for name in REQUIRED_FILES:
        full = os.path.join(path, name)
        if not os.path.isfile(full):
            problems.append(f"缺 {name}")
            continue
        size = os.path.getsize(full)
        if size == 0:
            problems.append(f"{name} 是空文件")
        elif size < POINTER_BYTES and name.endswith((".pth", ".pt", ".safetensors")):
            problems.append(
                f"{name} 只有 {size} 字节，像是 Git LFS 指针（没真正下载完）"
            )
    for name in REQUIRED_DIRS:
        if not os.path.isdir(os.path.join(path, name)):
            problems.append(f"缺目录 {name}/")
    return problems
