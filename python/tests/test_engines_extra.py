"""新增引擎的单元测试（不碰真模型）。

只测「不需要权重、不需要 GPU」的纯逻辑：
* kokoro：音色 id → KPipeline 的 lang_code；
* qwen-tts：仓库名 → 变体（design / custom / clone）；
* external：点下载/加载就直接给出「为什么不能跑」，而不是下 10 GB；
* breeze：没有 CUDA 时 require_cuda 必须直接拒绝（用户要求「不能使用」）。
"""

import os
import sys
import types
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from tts_worker.base import Config, EngineError  # noqa: E402
from tts_worker.engines import breeze, external, kokoro, qwen_tts  # noqa: E402


def _cfg(model_name="测试模型", **kwargs):
    return Config(model_id="x", model_name=model_name, engine=kwargs.pop("engine", "kokoro"), **kwargs)


class KokoroLangTest(unittest.TestCase):
    def test_lang_from_voice(self):
        self.assertEqual(kokoro.lang_of("zf_xiaoxiao"), "z")
        self.assertEqual(kokoro.lang_of("am_michael"), "a")
        self.assertEqual(kokoro.lang_of("bf_emma"), "b")
        self.assertEqual(kokoro.lang_of("jf_alpha"), "j")

    def test_unknown_voice_falls_back_to_american_english(self):
        self.assertEqual(kokoro.lang_of(""), "a")
        self.assertEqual(kokoro.lang_of("whatever"), "a")
        self.assertEqual(kokoro.lang_of("q_x"), "a")


class QwenModeTest(unittest.TestCase):
    def test_mode_by_repo_name(self):
        self.assertEqual(qwen_tts.mode_of("Qwen/Qwen3-TTS-12Hz-1.7B-VoiceDesign"), "design")
        self.assertEqual(qwen_tts.mode_of("Qwen/Qwen3-TTS-12Hz-0.6B-CustomVoice"), "custom")
        self.assertEqual(qwen_tts.mode_of("Qwen/Qwen3-TTS-12Hz-1.7B-Base"), "clone")

    def test_mode_unknown_defaults_to_clone(self):
        self.assertEqual(qwen_tts.mode_of(""), "clone")

    def test_clone_without_ref_audio_is_explained(self):
        engine = qwen_tts.QwenTTSEngine(_cfg(engine="qwen-tts", repo="Qwen/Qwen3-TTS-12Hz-1.7B-Base"))
        with self.assertRaises(EngineError) as ctx:
            engine._reference()
        self.assertIn("ref_audio", str(ctx.exception))

    def test_design_without_instruction_is_explained(self):
        engine = qwen_tts.QwenTTSEngine(_cfg(engine="qwen-tts"))
        with self.assertRaises(EngineError) as ctx:
            engine._instruction_hint()
        self.assertIn("音色描述", str(ctx.exception))


class QwenFromPretrainedTest(unittest.TestCase):
    """不同版本的 qwen-tts 接受的 from_pretrained 参数不一样，要能一层层降级。"""

    class _Cls:
        def __init__(self, accepted):
            self.accepted = accepted
            self.calls = []

        def from_pretrained(self, path, **kwargs):
            self.calls.append(sorted(kwargs))
            unknown = [k for k in kwargs if k not in self.accepted]
            if unknown:
                raise TypeError("got an unexpected keyword argument %r" % unknown[0])
            return {"path": path, "kwargs": kwargs}

    def _engine(self):
        return qwen_tts.QwenTTSEngine(_cfg(engine="qwen-tts"))

    def test_keeps_all_kwargs_when_supported(self):
        cls = self._Cls({"device_map", "dtype", "attn_implementation"})
        model = self._engine()._from_pretrained(
            cls, "/w", {"device_map": "cpu", "dtype": "float32", "attn_implementation": "eager"}
        )
        self.assertEqual(len(cls.calls), 1)
        self.assertEqual(model["kwargs"]["device_map"], "cpu")

    def test_drops_rejected_kwargs(self):
        cls = self._Cls({"device_map"})  # 只认 device_map
        model = self._engine()._from_pretrained(
            cls, "/w", {"device_map": "cpu", "dtype": "float32", "attn_implementation": "eager"}
        )
        self.assertEqual(model["kwargs"], {"device_map": "cpu"})

    def test_falls_back_to_no_kwargs(self):
        cls = self._Cls(set())  # 什么都不认
        model = self._engine()._from_pretrained(cls, "/w", {"device_map": "cpu"})
        self.assertEqual(model["kwargs"], {})

    def test_other_errors_are_engine_errors(self):
        class Boom:
            def from_pretrained(self, path, **kwargs):
                raise RuntimeError("权重坏了")

        with self.assertRaises(EngineError) as ctx:
            self._engine()._from_pretrained(Boom(), "/w", {"device_map": "cpu"})
        self.assertIn("权重坏了", str(ctx.exception))


class ExternalEngineTest(unittest.TestCase):
    def _engine(self, **options):
        cfg = _cfg(
            model_name="Fish Speech S2 Pro",
            engine="external",
            repo="fishaudio/s2-pro",
            options=options,
        )
        return external.ExternalEngine(cfg)

    def test_prefetch_refuses_before_downloading(self):
        engine = self._engine(hint="需要 CUDA + SGLang", docs="https://github.com/fishaudio/fish-speech")
        with self.assertRaises(EngineError) as ctx:
            engine.prefetch()
        message = str(ctx.exception)
        self.assertIn("没有内置引擎", message)
        self.assertIn("需要 CUDA + SGLang", message)
        self.assertIn("github.com/fishaudio/fish-speech", message)

    def test_load_and_synth_also_refuse(self):
        engine = self._engine()
        with self.assertRaises(EngineError):
            engine.load()
        with self.assertRaises(EngineError):
            engine.synthesize("你好", None, 1.0, "/tmp/x.wav")


class BreezeCudaGateTest(unittest.TestCase):
    """用户要求：检测到没有 CUDA 时，Breeze 直接「不能使用」。"""

    def _with_torch(self, available, allow_cpu=False):
        fake = types.SimpleNamespace(
            __version__="2.9.1+cpu",
            cuda=types.SimpleNamespace(is_available=lambda: available),
        )
        original = sys.modules.get("torch")
        sys.modules["torch"] = fake
        cfg = _cfg(engine="breeze", options={"allow_cpu": True} if allow_cpu else {})
        try:
            breeze.require_cuda(cfg)
        finally:
            if original is None:
                sys.modules.pop("torch", None)
            else:
                sys.modules["torch"] = original

    def test_refuses_without_cuda(self):
        with self.assertRaises(EngineError) as ctx:
            self._with_torch(available=False)
        message = str(ctx.exception)
        self.assertIn("不能使用", message)
        self.assertIn("kokoro-82m", message)

    def test_allows_cuda(self):
        self._with_torch(available=True)  # 不抛就是通过

    def test_allow_cpu_opt_in(self):
        self._with_torch(available=False, allow_cpu=True)

    def test_prefetch_checks_before_download(self):
        engine = breeze.BreezeEngine(_cfg(engine="breeze", repo="BreezeBlue/Breeze-TTS-2"))
        original = sys.modules.get("torch")
        sys.modules["torch"] = types.SimpleNamespace(
            __version__="2.9.1+cpu", cuda=types.SimpleNamespace(is_available=lambda: False)
        )
        try:
            with self.assertRaises(EngineError) as ctx:
                engine.prefetch()
        finally:
            if original is None:
                sys.modules.pop("torch", None)
            else:
                sys.modules["torch"] = original
        self.assertIn("不能使用", str(ctx.exception))


if __name__ == "__main__":
    unittest.main()
