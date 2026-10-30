"""Breeze TTS 2 引擎：官方推理代码 + 权重。

为什么不用 `hf-transformers`：`BreezeBlue/Breeze-TTS-2` 的 `config.json` 写的是
`model_type = "breeze"`，transformers 至今没有实现这个架构，仓库里也没有
`modeling_*.py` / `auto_map`，所以 `AutoModel` 一定加载不了（`hf.arch_problem()` 会给出同样的诊断）。

官方的推理代码在 `github.com/breezeblue-ai/breeze-tts`（Apache-2.0），用法是：

```python
from breeze_infer.runtime import load_runtime, resolve_device, set_all_seeds
from breeze_infer.templates import get_template, prepare_inputs, select_template_name
from models.fast_streaming import FastBreezeStreamingRuntime, FastStreamingConfig
```

所以本引擎分两步：
1. `prefetch()`：下 HF 快照（复用 `hub_utils`，支持镜像/续传/进度）+ 拉一份官方代码到
   `options.code_dir`（默认 `<cache>/breeze-tts`，走 codeload 的 zipball，不需要 git）；
2. `load()` / `synthesize()`：把代码目录塞进 `sys.path`，按官方 API 一个流式 chunk 一个
   chunk 地取音频，最后写成 wav。

注意它按官方要求需要 **NVIDIA CUDA 显卡**（检查点里 `dtype=bfloat16`，官方 README 建议 12 GB+），
纯 CPU 环境只会给你一句明确的报错，不会假装配好了。
"""

from __future__ import annotations

import io
import os
import sys
import urllib.request
import zipfile
from typing import Any, Dict, List, Optional, Tuple

from .. import audio, hub_utils, protocol
from ..base import Config, Engine, EngineError

# 官方推理代码仓库（zipball 直链；GitHub 的 api/raw 域名常被墙，codeload 一般能直连）
CODE_REPO = "breezeblue-ai/breeze-tts"
CODE_URL = "https://codeload.github.com/{repo}/zip/refs/heads/{ref}"
# 直连失败时按 `TTS_BREEZE_MIRROR` / `TTS_PBS_MIRROR` / 下面这两个前缀重试（与 pythons 下载同一套约定）
DEFAULT_MIRRORS = ("https://ghfast.top/", "https://ghproxy.net/")

# 官方 requirements.txt 里的关键版本（写进报错，省得用户自己去翻 README）
OFFICIAL_PINS = "torch==2.9.1 / torchaudio==2.9.1 / transformers==4.57.3 / qwen-tts==0.1.1"

# Breeze 把固定音色叫 S0、S1…，其余字符串按「音色描述（voice design）」处理
DEFAULT_SPEAKER = "S0"
# 这些 voice id 只表示「用默认音色」，别当成音色描述
IGNORED_VOICES = ("", "default", "auto", "none")


def looks_like_speaker(name: str) -> bool:
    """`S0` / `S1` / `[S0]` 这种是内置说话人，别的字符串当音色描述。"""
    text = name.strip().strip("[]")
    return len(text) >= 2 and text[0] in "Ss" and text[1:].isdigit()


def build_request(
    text: str,
    voice: Optional[str],
    options: Dict[str, Any],
    ref_audio: Optional[str] = None,
    ref_text: Optional[str] = None,
) -> Tuple[Dict[str, Any], List[str]]:
    """拼出官方代码要的 request 字典（`speaker` / `instruction` / `ref_audio_path`）。

    返回 (request, 提示列表)；提示只写日志，不影响请求本身。

    音色的三种玩法（和官方 CLI 参数一一对应）：
    - `voice` 是 `S0` 之类，或 `options.speaker`：固定内置说话人；
    - `voice` 是一句话，或 `options.instruction`：Voice Design / Voice Direction（CFG 放大更好）；
    - `ref_audio` + `ref_text`（请求里选的克隆音色），或
      `options.ref_audio` + `options.ref_text`：零样本克隆（两者必须成对）。
    """
    notes: List[str] = []
    speaker = str(options.get("speaker") or DEFAULT_SPEAKER).strip() or DEFAULT_SPEAKER
    instruction = str(options.get("instruction") or "").strip()

    picked = (voice or "").strip()
    if picked.lower() in IGNORED_VOICES:
        picked = ""
    if picked:
        if looks_like_speaker(picked):
            speaker = picked.strip("[]")
        else:
            instruction = picked
            notes.append(f"把 voice 当成音色描述（voice design）：{instruction}")

    request: Dict[str, Any] = {"id": "single-request", "text": text, "speaker": speaker}
    if instruction:
        request["instruction"] = instruction

    # 请求里选的参考音频优先于 options 里写死的
    ref_audio = str(ref_audio or options.get("ref_audio") or "").strip()
    ref_text = str(ref_text or options.get("ref_text") or "").strip()
    if ref_audio or ref_text:
        if not (ref_audio and ref_text):
            raise EngineError(
                "零样本克隆要同时给参考音频和它的文字稿："
                "options.ref_audio 与 options.ref_text 必须成对出现。"
            )
        if not os.path.isfile(ref_audio):
            raise EngineError(f"参考音频不存在: {ref_audio}")
        request["ref_audio_path"] = ref_audio
        request["ref_text"] = ref_text
    return request, notes


def code_dir_of(cfg: Config) -> str:
    """官方推理代码放哪儿：`options.code_dir` > `<cache 的上一级>/breeze-tts`。"""
    explicit = str(cfg.option.get("code_dir") or "").strip()
    if explicit:
        return os.path.abspath(os.path.expanduser(explicit))
    base = cfg.cache_dir or os.path.join(os.getcwd(), ".cache")
    return os.path.join(os.path.dirname(os.path.abspath(base)), "breeze-tts")


def has_code(path: str) -> bool:
    return os.path.isfile(os.path.join(path, "infer.py")) and os.path.isdir(
        os.path.join(path, "breeze_infer")
    )


def _mirror_urls(url: str) -> List[str]:
    candidates = [url]
    for env in ("TTS_BREEZE_MIRROR", "TTS_PBS_MIRROR"):
        mirror = (os.environ.get(env) or "").strip()
        if mirror:
            if "{url}" in mirror:
                candidates.append(mirror.replace("{url}", url))
            else:
                candidates.append(mirror.rstrip("/") + "/" + url)
    for mirror in DEFAULT_MIRRORS:
        candidates.append(mirror.rstrip("/") + "/" + url)
    return candidates


def fetch_code(dest: str, ref: str = "main") -> str:
    """下载官方推理代码（zipball）并解包到 `dest`；`dest` 可用时直接返回。"""
    if has_code(dest):
        return dest
    url = CODE_URL.format(repo=CODE_REPO, ref=ref)
    last: Optional[Exception] = None
    for idx, candidate in enumerate(_mirror_urls(url)):
        if idx:
            protocol.log(f"代码仓库直连失败，改用镜像：{candidate}", "warn")
        try:
            protocol.progress("download", None, f"下载官方推理代码（{CODE_REPO}@{ref}）")
            with urllib.request.urlopen(candidate, timeout=60) as resp:
                blob = resp.read()
            _unzip_to(blob, dest)
            protocol.log(f"官方推理代码已就绪：{dest}（{len(blob)} 字节）")
            return dest
        except Exception as exc:  # 网络/解包失败都继续试下一个镜像
            last = exc
            continue
    raise EngineError(
        f"下载官方推理代码失败（{CODE_REPO}@{ref}）：{last}\n"
        f"可以手动 clone 后用 options.code_dir 指过去：git clone https://github.com/{CODE_REPO}"
    )


def _unzip_to(blob: bytes, dest: str) -> None:
    """把 GitHub zipball 摊平到 dest（zip 里第一层是 `breeze-tts-main/`）。"""
    with zipfile.ZipFile(io.BytesIO(blob)) as zf:
        names = zf.namelist()
        prefix = ""
        for name in names:
            if "/" in name:
                prefix = name.split("/", 1)[0] + "/"
                break
        os.makedirs(dest, exist_ok=True)
        for info in zf.infolist():
            if info.is_dir() or not info.filename.startswith(prefix):
                continue
            rel = info.filename[len(prefix) :]
            if not rel or rel.startswith("."):
                continue
            target = os.path.join(dest, *rel.split("/"))
            os.makedirs(os.path.dirname(target) or dest, exist_ok=True)
            with zf.open(info) as src, open(target, "wb") as out:
                out.write(src.read())


class BreezeEngine(Engine):
    name = "breeze"

    def __init__(self, cfg: Config) -> None:
        super().__init__(cfg)
        self.runtime = None
        self.tokenizer = None
        self.model = None
        self.audio_tokenizer = None
        self.local_path: Optional[str] = None
        self.code_path: Optional[str] = None
        self.sample_rate = int(cfg.sample_rate or 0) or 24000
        self.device = "cpu"
        self.torch = None
        self.mods: Dict[str, Any] = {}
        self._voices: List[str] = []

    # ------------------------------------------------------------------
    # 下载
    # ------------------------------------------------------------------
    def prefetch(self) -> Dict[str, Any]:
        # 先判断能不能跑：官方只支持 CUDA，没显卡就别下 10 GB 权重了
        require_cuda(self.cfg)
        path = self._weights()
        code = fetch_code(code_dir_of(self.cfg), str(self.cfg.option.get("code_ref") or "main"))
        self.code_path = code
        tokenizer_dir = os.path.join(path, "audio_tokenizer")
        if not os.path.isdir(tokenizer_dir):
            raise EngineError(
                f"{self.cfg.repo} 里没有 audio_tokenizer/ 目录，"
                "Breeze 的权重包里必须带这个（官方快照是完整的）。"
            )
        protocol.log(f"权重目录：{path}\n推理代码：{code}")
        return {
            "local_path": path,
            "code_dir": code,
            "files": len(os.listdir(path)),
            "structure": "breeze-official",
        }

    def _weights(self) -> str:
        if self.local_path:
            return self.local_path
        local_dir = str(self.cfg.option.get("local_dir") or "").strip()
        if local_dir:
            if not os.path.isdir(local_dir):
                raise EngineError(f"local_dir 不存在: {local_dir}")
            self.local_path = local_dir
            return local_dir
        if not self.cfg.repo:
            raise EngineError("breeze 引擎需要 repo 或 options.local_dir 指向权重目录")
        self.local_path = hub_utils.snapshot(
            self.cfg.repo, self.cfg.cache_dir, self.cfg.option
        )
        return self.local_path

    # ------------------------------------------------------------------
    # 加载
    # ------------------------------------------------------------------
    def _import_official(self) -> Dict[str, Any]:
        """把官方代码目录加进 sys.path，返回需要的几个入口。"""
        code = self.code_path or fetch_code(
            code_dir_of(self.cfg), str(self.cfg.option.get("code_ref") or "main")
        )
        self.code_path = code
        if code not in sys.path:
            # 追加到末尾：官方代码包叫 `models` / `breeze_infer`，放末尾不会盖住我们自己的模块
            sys.path.append(code)
        missing = [
            name
            for name in ("torch", "transformers", "qwen_tts", "soundfile")
            if _find_spec(name) is None
        ]
        if missing:
            raise EngineError(
                "breeze 依赖不可用（缺 "
                + "、".join(missing)
                + "）。这个模型要装 `breeze` extras："
                + OFFICIAL_PINS
                + "；到「Python 环境」页重新装依赖，或 just env-model breeze-tts-2。"
            )
        try:
            import torch
            from breeze_infer import runtime as official_runtime  # type: ignore
            from breeze_infer import templates as official_templates  # type: ignore
            from models import fast_streaming as official_streaming  # type: ignore
        except Exception as exc:
            raise EngineError(
                "官方推理代码导入失败（breeze-tts）。"
                f"代码目录：{code}\n原始错误: {exc}"
            )
        return {
            "torch": torch,
            "runtime": official_runtime,
            "templates": official_templates,
            "streaming": official_streaming,
        }

    def _pick_device(self, torch: Any) -> str:
        want = str(self.cfg.option.get("device") or "auto").strip()
        if want and want != "auto":
            return want
        return "cuda:0" if torch.cuda.is_available() else "cpu"

    def load(self) -> Dict[str, Any]:
        require_cuda(self.cfg)
        path = self._weights()
        mods = self._import_official()
        self.mods = mods
        torch = mods["torch"]
        device = self._pick_device(torch)
        self.device = device
        if device.startswith("cpu"):
            # 走到这里说明用户显式开了 options.allow_cpu：不拦，但把话说死
            protocol.log(
                "options.allow_cpu = true：Breeze 在 CPU 上会慢到几乎没有实用性"
                "（官方只支持 CUDA，建议 12 GB+ 显存）。",
                "warn",
            )

        protocol.progress("load", 10, f"加载权重（{os.path.basename(path)}，device={device}）")
        tokenizer, model, audio_tokenizer = mods["runtime"].load_runtime(
            _as_path(path),
            device=device,
            attn_implementation=str(self.cfg.option.get("attn") or "eager"),
        )
        mods["runtime"].update_generation_config_for_breeze(model)

        max_new_tokens = int(self.cfg.option.get("max_new_tokens") or 1500)
        max_seq_len = int(self.cfg.option.get("max_seq_len") or 2048)
        streaming = mods["streaming"]
        config = streaming.FastStreamingConfig(
            max_new_tokens=max_new_tokens,
            max_seq_len=max_seq_len,
            fast_all=self.cfg.option.get("fast_all"),
            repetition_penalty=float(self.cfg.option.get("repetition_penalty") or 1.1),
        )
        self.runtime = streaming.FastBreezeStreamingRuntime(
            model, audio_tokenizer, config, tokenizer=tokenizer
        )
        self.tokenizer, self.model, self.audio_tokenizer = tokenizer, model, audio_tokenizer
        self.torch = torch
        self.sample_rate = int(getattr(self.runtime, "sample_rate", 0) or self.sample_rate)
        self._voices = self.voices()

        protocol.progress("load", 100, "模型就绪")
        protocol.log(
            f"加载完成：BreezeForConditionalGeneration / sample_rate={self.sample_rate} / "
            f"device={device} / 官方代码 {self.code_path}"
        )
        return {
            "voices": self._voices,
            "sample_rate": self.sample_rate,
            "device": device,
            "model_class": type(model).__name__,
            "local_path": path,
            "code_dir": self.code_path,
        }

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
        if self.runtime is None:
            self.load()
        _assert_cuda_ready(self.torch, self.device)

        ref_audio, ref_text = self.reference(extra)
        if ref_audio and not ref_text:
            raise EngineError(
                "Breeze 做零样本克隆时还要给参考音频的文字稿："
                "在「参考文本」里填上这段音频说的是什么，或者改用内置说话人（S0/S1…）。"
            )
        request, notes = build_request(text, voice, self.cfg.option, ref_audio, ref_text)
        for note in notes:
            protocol.log(note)
        templates = self._mods()["templates"]
        cfg_scale = float(self.cfg.option.get("cfg_scale") or 1.0)
        seed = int(self.cfg.option.get("seed") or 42)

        protocol.progress("synth", 10, f"推理中（speaker={request['speaker']}）")
        set_all_seeds = self._mods()["runtime"].set_all_seeds
        set_all_seeds(seed)
        inputs = templates.prepare_inputs(
            self.tokenizer,
            self.audio_tokenizer,
            self.model,
            [request],
            templates.get_template(templates.select_template_name(request)),
            guidance_scale=cfg_scale,
            guidance_scale_ref=None,
            guidance_scale_ins=None,
        )

        chunks: List[float] = []
        total = 0
        for chunk in self.runtime.iter_audio_chunks(
            inputs, request_id="tts-manager", seed=seed
        ):
            data = _as_list(getattr(chunk, "audio", chunk))
            if not data:
                continue
            chunks.extend(data)
            total += 1
            protocol.progress(
                "synth",
                min(95, 10 + total),  # 官方不给总步数，用块数做个粗粒度爬升
                f"已生成 {total} 段（{len(chunks)} 采样点）",
            )

        if not chunks:
            raise EngineError("Breeze 没有产出任何音频（文本可能为空或全被过滤掉了）")

        samples = audio.adjust_speed(chunks, self.sample_rate, speed)
        audio.write_wav(out_path, samples, self.sample_rate)
        protocol.progress("synth", 100, "合成完成")
        return {
            "audio_path": out_path,
            "sample_rate": self.sample_rate,
            "duration_ms": audio.duration_ms(samples, self.sample_rate),
            "chunks": total,
        }

    # ------------------------------------------------------------------
    def _mods(self) -> Dict[str, Any]:
        return self.mods

    def shutdown(self) -> None:
        self.runtime = None
        self.model = None
        self.tokenizer = None
        self.audio_tokenizer = None
        try:
            import gc

            gc.collect()
            if self.torch is not None and self.torch.cuda.is_available():
                torch.cuda.empty_cache()
        except Exception:
            pass


def _as_path(path: str):
    from pathlib import Path

    return Path(path)


def _as_list(value: Any) -> List[float]:
    if value is None:
        return []
    if hasattr(value, "tolist"):
        value = value.tolist()
    if isinstance(value, (list, tuple)) and value and isinstance(value[0], (list, tuple)):
        value = value[0]
    try:
        return [float(x) for x in value]
    except Exception:
        return []


def require_cuda(cfg: Config) -> None:
    """没有 CUDA 就直接拒绝（用户明确要求：检测不到显卡就提示「不能使用」）。

    官方实现是 bfloat16 + CUDA graph，CPU 上既慢到没有意义、部分算子还可能不支持，
    所以默认直接拦；`[models.options] allow_cpu = true` 才放行（自担风险）。
    """
    if bool(cfg.option.get("allow_cpu")):
        return
    try:
        import torch
    except Exception as exc:
        # torch 都没装（依赖还没装完）时不要误报成「没有显卡」
        raise EngineError(
            "Breeze 需要 torch + CUDA，但当前环境还导入不了 torch（依赖没装好）：%s" % exc
        ) from exc
    if torch.cuda.is_available():
        return
    raise EngineError(
        "本机没有可用的 CUDA，BreezeTTS 2 不能使用。\n"
        f"探测结果：torch {torch.__version__}，torch.cuda.is_available() = False"
        "（没有 NVIDIA 显卡，或者装的是 CPU 版 torch）。\n"
        "官方实现只支持 CUDA（bf16 + CUDA graph，建议 12 GB 以上显存），"
        "所以这里连权重都不建议下。\n"
        "想现在就能听到声音：换 xtts-v2 / kokoro-82m / chattts（CPU 可跑），或者 edge-tts（在线）。\n"
        "真要在 CPU 上硬试，可以在 [models.options] 里加 allow_cpu = true。"
    )


def _find_spec(name: str) -> Any:
    import importlib.util

    try:
        return importlib.util.find_spec(name)
    except Exception:
        return None


def _assert_cuda_ready(torch: Any, device: str) -> None:
    """官方实现只跑 CUDA；CPU 上允许跑（非常慢），但 CPU + bf16 基本没戏时提前说清楚。"""
    if not device.startswith("cuda"):
        return
    if not torch.cuda.is_available():
        raise EngineError(
            "device=cuda 但 torch 看不到 CUDA（装的是 CPU 版 torch，或者没有 NVIDIA 显卡）。"
            "把 options.device 改成 auto / cpu，或者换 xtts-v2、edge-tts。"
        )
