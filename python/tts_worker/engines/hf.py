"""通用 HuggingFace transformers 引擎。

面向 "Hub 上的任意 TTS 仓库"（例如 `BreezeBlue/Breeze-TTS-2`）：
1. 用 huggingface_hub 下载快照（支持 HF_ENDPOINT 镜像）；
2. 用 transformers 的 AutoProcessor / AutoModel 加载（trust_remote_code 可关）；
3. 依次尝试几种常见的推理接口，第一个成功的即采用。

因为不同仓库的推理签名差异很大，这里把每次尝试都写进日志，
失败时把所有尝试的错误一起抛出，方便定位。
"""

from __future__ import annotations

import json
import os
from typing import Any, Dict, List, Optional, Set

from .. import audio, hub_utils, protocol
from ..base import Config, Engine, EngineError

# 已知「AutoModel 一定加载不了、得用官方推理代码」的架构，附带一句人话说明。
# 这类仓库的 config.json 里有 model_type，但满世界（含最新 transformers）都没有实现，
# 仓库自己也不带 modeling_*.py / auto_map，所以 trust_remote_code 也救不了。
ARCH_HINTS: Dict[str, str] = {
    "breeze": (
        "Breeze TTS 2 的推理代码不在仓库里，要用官方的 breeze-tts"
        "（github.com/breezeblue-ai/breeze-tts，infer.py / breeze_infer），"
        "并且要求 12 GB 以上的 NVIDIA CUDA 显卡（它没有 CPU 推理路径）。"
    ),
}


def _peek_config(root: str) -> Optional[Dict[str, Any]]:
    """读快照里的 config.json（拿 model_type / architectures / auto_map）。"""
    try:
        with open(os.path.join(root, "config.json"), "r", encoding="utf-8") as fh:
            data = json.load(fh)
    except Exception:
        return None
    return data if isinstance(data, dict) else None


def _has_remote_code(root: str) -> bool:
    """仓库里是否自带 transformers 自定义代码（顶层 *.py，如 modeling_xxx.py）。"""
    try:
        return any(name.endswith(".py") for name in os.listdir(root))
    except OSError:
        return False


def _known_model_types() -> Optional[Set[str]]:
    """已安装 transformers 认识的 model_type；没装（或读不到）时返回 None。"""
    try:
        from transformers.models.auto.configuration_auto import CONFIG_MAPPING

        return set(CONFIG_MAPPING.keys())
    except Exception:
        return None


def _transformers_version() -> str:
    try:
        import transformers

        return str(getattr(transformers, "__version__", "?"))
    except Exception:
        return "未安装"


def arch_problem(
    root: str,
    known: Optional[Set[str]] = None,
    hint: str = "",
) -> Optional[str]:
    """诊断「为什么这个仓库 AutoModel 加载不了」；能正常加载时返回 None。

    三种情况放行（返回 None）：
    - 仓库带 remote code / auto_map：`trust_remote_code=True` 就能加载；
    - config.json 里的 model_type 已安装的 transformers 认识；
    - 拿不到 config.json 或者拿不到 transformers 的架构表（不下判断，别误报）。

    `known` 用于测试注入架构表，正常调用留空即可。
    """
    cfg = _peek_config(root)
    if not cfg:
        return None
    model_type = str(cfg.get("model_type") or "").strip()
    if not model_type:
        return None
    if cfg.get("auto_map") or _has_remote_code(root):
        return None
    table = _known_model_types() if known is None else known
    if table is None or model_type in table:
        return None

    architectures = cfg.get("architectures") or []
    arch = str(architectures[0]) if architectures else ""
    lines = [
        "这个仓库不能由 transformers 的 AutoModel 直接加载：",
        f"· config.json 的 model_type = {model_type}"
        + (f"（architectures = {arch}）" if arch else "")
        + f"，已安装的 transformers {_transformers_version()} 里没有这个架构；",
        "· 仓库也没带 modeling_*.py / auto_map，所以 trust_remote_code 帮不上；",
    ]
    known_hint = ARCH_HINTS.get(model_type, "")
    if known_hint:
        lines.append("· " + known_hint)
    else:
        lines.append(
            "· 换更新的 transformers 要先确认它已支持该架构，"
            "否则只能等官方推理代码，或用 options.local_dir 指向已转换好的目录。"
        )
    if hint:
        lines.append("· " + hint)
    return "\n".join(lines)


class HfTransformersEngine(Engine):
    name = "hf-transformers"

    def __init__(self, cfg: Config) -> None:
        super().__init__(cfg)
        self.model = None
        self.processor = None
        self.torch = None
        self.local_path: Optional[str] = None
        self.device = "cpu"
        self.sample_rate = int(cfg.sample_rate or 0) or 24000
        self._voices: List[str] = []
        self._attempts: List[str] = []

    # ------------------------------------------------------------------
    # 下载
    # ------------------------------------------------------------------
    def prefetch(self) -> Dict[str, Any]:
        path = self._download()
        files = hub_utils.list_files(self.cfg.repo)
        hint = "unknown"
        if hub_utils.has_pattern(files, ".gguf"):
            hint = "gguf"
        elif hub_utils.has_pattern(files, ".onnx"):
            hint = "onnx"
        elif hub_utils.has_pattern(files, "modeling_"):
            hint = "custom-code"
        elif hub_utils.has_pattern(files, "config.json"):
            hint = "transformers"
        protocol.log(f"仓库结构：{hint}（共 {len(files)} 个文件）")

        # 权重下完、装好依赖之前先把架构问题说清楚：别让用户等 2 GB 下完才发现加载不了
        problem = arch_problem(path, hint=str(self.cfg.option.get("hint") or ""))
        if problem:
            protocol.log(problem, "warn")
        return {
            "local_path": path,
            "files": len(files),
            "structure": hint,
            "arch_problem": problem,
        }

    def _download(self) -> str:
        if self.local_path:
            return self.local_path
        local_dir = self.cfg.option.get("local_dir")
        if local_dir:
            if not os.path.isdir(local_dir):
                raise EngineError(f"local_dir 不存在: {local_dir}")
            self.local_path = local_dir
            protocol.log(f"使用本地权重目录: {local_dir}")
            return local_dir
        if not self.cfg.repo:
            raise EngineError("该模型没有配置 repo，也没有 local_dir")
        path = hub_utils.snapshot(self.cfg.repo, self.cfg.cache_dir, self.cfg.option)
        self.local_path = path
        return path

    # ------------------------------------------------------------------
    # 加载
    # ------------------------------------------------------------------
    def _import_deps(self):
        try:
            import torch  # noqa: F401
            from transformers import AutoModel, AutoProcessor  # noqa: F401
        except Exception as exc:
            raise EngineError(
                "transformers 依赖不可用，请先准备 python 环境（UI: 准备环境 / just env）。"
                f"原始错误: {exc}"
            )
        return torch, AutoModel, AutoProcessor

    def _pick_device(self) -> str:
        want = str(self.cfg.option.get("device", "auto"))
        if want != "auto":
            return want
        try:
            if self.torch.cuda.is_available():
                return "cuda"
            if getattr(self.torch.backends, "mps", None) and self.torch.backends.mps.is_available():
                return "mps"
        except Exception:
            pass
        return "cpu"

    def _pick_dtype(self):
        name = str(self.cfg.option.get("dtype", "auto"))
        if name == "auto":
            return None
        mapping = {
            "float32": self.torch.float32,
            "float16": self.torch.float16,
            "bfloat16": self.torch.bfloat16,
        }
        return mapping.get(name)

    def load(self) -> Dict[str, Any]:
        path = self._download()
        torch, AutoModel, AutoProcessor = self._import_deps()
        self.torch = torch

        if self.cfg.option.get("threads"):
            torch.set_num_threads(int(self.cfg.option["threads"]))

        trust = bool(self.cfg.option.get("trust_remote_code", True))
        device = self._pick_device()
        dtype = self._pick_dtype()
        self.device = device

        protocol.progress("load", 5, f"加载 processor（{os.path.basename(path)}）")
        try:
            self.processor = AutoProcessor.from_pretrained(
                path, trust_remote_code=trust
            )
        except Exception as exc:
            self.processor = None
            protocol.log(f"AutoProcessor 加载失败（可能缺少 processor 配置）: {exc}", "warn")

        protocol.progress("load", 40, f"加载模型（device={device}）")
        kwargs: Dict[str, Any] = {"trust_remote_code": trust}
        if dtype is not None:
            kwargs["torch_dtype"] = dtype
        try:
            self.model = AutoModel.from_pretrained(path, **kwargs)
        except Exception as exc:
            problem = arch_problem(path, hint=str(self.cfg.option.get("hint") or ""))
            if problem:
                raise EngineError(f"AutoModel 无法加载该仓库：{exc}\n{problem}")
            raise EngineError(
                f"AutoModel 无法加载该仓库：{exc}\n"
                "提示：若仓库是 GGUF/ONNX 权重，需要对应引擎；"
                "若是纯推理脚本仓库，可用 options.local_dir 指向已转换的 transformers 目录。"
            )

        self.model.eval()
        if device != "cpu":
            try:
                self.model.to(device)
            except Exception as exc:
                protocol.log(f"迁移到 {device} 失败，回退 CPU: {exc}", "warn")
                self.device = device = "cpu"

        self.sample_rate = self._detect_sample_rate(path)
        self._voices = hub_utils.extract_voices(path) or self.voices()

        protocol.progress("load", 100, "模型就绪")
        protocol.log(
            f"加载完成：{type(self.model).__name__} / sample_rate={self.sample_rate} / "
            f"device={device} / voices={self._voices[:8]}"
        )
        return {
            "voices": self._voices,
            "sample_rate": self.sample_rate,
            "device": device,
            "model_class": type(self.model).__name__,
            "local_path": path,
        }

    def _detect_sample_rate(self, path: str) -> int:
        candidates = []
        try:
            candidates.append(getattr(self.model.config, "sampling_rate", None))
            candidates.append(getattr(self.model.config, "sample_rate", None))
        except Exception:
            pass
        if self.processor is not None:
            fe = getattr(self.processor, "feature_extractor", None)
            candidates.append(getattr(fe, "sampling_rate", None))
        candidates.append(self.cfg.sample_rate or None)
        for value in candidates:
            try:
                if value:
                    return int(value)
            except Exception:
                continue
        return 24000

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
            self.load()
        voice = voice or (self._voices[0] if self._voices else None)

        protocol.progress("synth", 10, f"推理中（voice={voice}）")
        errors: List[str] = []
        waveform = None

        for name, fn in self._strategies(text, voice):
            try:
                waveform = fn()
                if waveform is not None:
                    protocol.log(f"推理接口命中：{name}")
                    self._attempts.append(name)
                    break
            except Exception as exc:  # 继续尝试下一个接口
                msg = f"{name}: {type(exc).__name__}: {exc}"
                errors.append(msg)
                protocol.log(f"接口 {msg}", "warn")

        if waveform is None:
            raise EngineError(
                "所有推理接口都失败了：\n- " + "\n- ".join(errors[:6])
            )

        samples = waveform
        if abs(speed - 1.0) > 1e-3:
            samples = audio.adjust_speed(samples, self.sample_rate, speed)
            protocol.log("语速调整使用线性重采样，音高会有轻微变化", "warn")

        protocol.progress("synth", 80, "写入 wav")
        audio.write_wav(out_path, samples, self.sample_rate)
        return {
            "audio_path": out_path,
            "sample_rate": self.sample_rate,
            "duration_ms": audio.duration_ms(samples, self.sample_rate),
            "meta": {
                "engine": self.name,
                "voice": voice,
                "device": self.device,
                "strategy": self._attempts[-1] if self._attempts else None,
            },
        }

    # -- 常见推理签名列表 -------------------------------------------------
    def _strategies(self, text: str, voice: Optional[str]):
        torch = self.torch

        def s_generate_kwargs():
            """新版 transformers 音频模型的 `generate(text=...)`。"""
            if not hasattr(self.model, "generate"):
                raise AttributeError("模型没有 generate()")
            kwargs: Dict[str, Any] = {"text": text}
            gen_cfg = getattr(self.model, "generation_config", None)
            if gen_cfg is not None:
                kwargs["generation_config"] = gen_cfg
            out = self.model.generate(**kwargs)
            return self._extract(out)

        def s_processor_generate():
            """VITS 风格：processor(text) -> generation -> waveform。"""
            if self.processor is None:
                raise AttributeError("没有 processor")
            inputs = self.processor(text=text, return_tensors="pt")
            if hasattr(inputs, "to"):
                inputs = inputs.to(self.device)
            elif isinstance(inputs, dict):
                inputs = {
                    k: (v.to(self.device) if hasattr(v, "to") else v)
                    for k, v in inputs.items()
                }
            with torch.no_grad():
                out = self.model.generate(**inputs)
            return self._extract(out)

        def s_tts_method():
            """Coqui/XTTS 风格：model.tts(text, speaker=...)。"""
            tts = getattr(self.model, "tts", None)
            if not callable(tts):
                raise AttributeError("模型没有 tts()")
            kwargs: Dict[str, Any] = {"text": text}
            if voice:
                kwargs["speaker"] = voice
            out = tts(**kwargs)
            return self._extract(out)

        def s_inference():
            """零样本推理：inference(text, refer_wav_path...)。"""
            fn = getattr(self.model, "inference", None)
            if not callable(fn):
                raise AttributeError("模型没有 inference()")
            out = fn(text)
            return self._extract(out)

        def s_forward():
            """直接 forward：model(**processor(text))。"""
            if self.processor is None:
                raise AttributeError("没有 processor")
            inputs = self.processor(text=text, return_tensors="pt")
            if isinstance(inputs, dict):
                inputs = {
                    k: (v.to(self.device) if hasattr(v, "to") else v)
                    for k, v in inputs.items()
                }
            with torch.no_grad():
                out = self.model(**inputs)
            return self._extract(out)

        return [
            ("generate(text=...)", s_generate_kwargs),
            ("generate(**processor)", s_processor_generate),
            ("model.tts()", s_tts_method),
            ("model.inference()", s_inference),
            ("model.forward()", s_forward),
        ]

    def _extract(self, out: Any) -> Optional[List[float]]:
        """从各种返回结构里取出波形。"""
        value = out
        if isinstance(out, dict):
            for key in ("waveform", "audio", "audio_values", "wav", "y"):
                if key in out:
                    value = out[key]
                    break
        elif isinstance(out, (list, tuple)) and out:
            for item in out:
                if hasattr(item, "shape") or isinstance(item, (list, tuple)):
                    value = item
                    break
        else:
            for attr in ("waveform", "audio", "audio_values", "wav"):
                if hasattr(out, attr):
                    value = getattr(out, attr)
                    break

        if value is None:
            raise ValueError(f"无法从返回类型 {type(out).__name__} 提取波形")

        if hasattr(value, "detach"):
            value = value.detach().cpu().float()
        if hasattr(value, "numpy"):
            value = value.numpy()
        if hasattr(value, "ndim") and getattr(value, "ndim", 0) > 1:
            # (batch, samples) / (samples, channels)
            shape = list(value.shape)
            if shape[0] == 1:
                value = value[0]
            elif shape[-1] <= 8:  # 通道数很少 -> 视为 (channels, samples)
                value = value[0]
        if hasattr(value, "tolist"):
            value = value.tolist()
        if not isinstance(value, (list, tuple)):
            value = [value]
        if value and isinstance(value[0], (list, tuple)):
            value = value[0]
        return [float(x) for x in value]

    def shutdown(self) -> None:
        self.model = None
        self.processor = None
        try:
            import gc

            gc.collect()
            if self.torch is not None and self.torch.cuda.is_available():
                self.torch.cuda.empty_cache()
        except Exception:
            pass
