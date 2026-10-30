"""`external` 引擎：只登记、不在本应用内跑。

有些模型本身很强，但没法塞进这里共用的 venv：

* **Fish Speech S2-Pro**（`fishaudio/s2-pro`）：官方推理是 `fish-speech` 仓库里的
  SGLang 引擎（4B 慢速 AR + 400M 快速 AR），只吃 NVIDIA + CUDA graph，
  权重还挂在 gate 后面（研究许可，非商用，需要自己在 HF 上同意条款）；
* **IndexTTS 2**（`IndexTeam/IndexTTS-2`）：官方 `index-tts` 仓库要求
  `python < 3.12`、`torch==2.8.*`、`transformers==4.52.1`、`numba/keras` 钉死版本，
  装进这个共享 venv 会把 `breeze`（transformers 4.57.3）和 `coqui` 一起打爆。

与其下 8~10 GB 权重、把环境搞坏、最后报一句看不懂的 ImportError，
不如在点「下载」的第一秒就说清楚：为什么不能跑、官方怎么跑。
理由和命令都从清单里来（`[models.options] hint` / `docs`），改 toml 就能换文案。
"""

from __future__ import annotations

from typing import Any, Dict, List, Optional

from ..base import Config, Engine, EngineError


def explain(cfg: Config, action: str) -> str:
    """拼一句完整的「为什么不能在本应用里 xxx」。"""
    hint = str(cfg.option.get("hint") or "").strip()
    docs = str(cfg.option.get("docs") or "").strip()
    lines = [f"{cfg.model_name} 没有内置引擎：这个模型需要用官方代码单独跑，本应用不能{action}。"]
    if hint:
        lines.append(hint)
    if docs:
        lines.append(f"官方说明：{docs}")
    lines.append("想看其它模型能不能跑，可以换 kokoro-82m / chattts / xtts-v2 / edge-tts。")
    return "\n".join(lines)


class ExternalEngine(Engine):
    """占位引擎：永远拒绝，但把原因和官方入口说清楚。"""

    name = "external"

    def __init__(self, cfg: Config) -> None:
        super().__init__(cfg)

    def load(self) -> Dict[str, Any]:
        raise EngineError(explain(self.cfg, "加载"))

    def prefetch(self) -> Dict[str, Any]:
        # 连权重都不下：下了也用不了，白占几十 GB 磁盘
        raise EngineError(explain(self.cfg, "下载权重"))

    def synthesize(
        self,
        text: str,
        voice: Optional[str],
        speed: float,
        out_path: str,
        extra: Optional[Dict[str, Any]] = None,
    ) -> Dict[str, Any]:
        raise EngineError(explain(self.cfg, "合成"))

    def voices(self) -> List[str]:
        return [v.get("id", "default") for v in self.cfg.voices] or ["default"]


__all__ = ["ExternalEngine", "explain"]
