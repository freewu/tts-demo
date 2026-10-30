"""克隆音色（参考音频）相关逻辑的单元测试。

三层各自钉一下：
* `Engine.reference()`：extra 里的 ref_audio / ref_text 怎么解析（不碰任何模型）；
* `breeze.build_request()`：请求里选的参考音频要压过 options 里写死的；
* `ChatTTSEngine._resolve_voice()` / `QwenTTSEngine`：音色参数的分派不依赖真模型。
"""

import os
import sys
import tempfile
import types
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from tts_worker import audio  # noqa: E402
from tts_worker.base import Config, Engine, EngineError  # noqa: E402
from tts_worker.engines import breeze, chattts  # noqa: E402


def _cfg(**kwargs):
    kwargs.setdefault("model_id", "demo")
    kwargs.setdefault("model_name", "Demo")
    kwargs.setdefault("engine", "demo")
    return Config(**kwargs)


def _touch(dirname, name="ref.wav"):
    path = os.path.join(dirname, name)
    with open(path, "wb") as handle:
        handle.write(b"RIFF")
    return path


def _wav(dirname, name="ref.wav", seconds=0.1):
    """一个真能被 audio.read_wav 读出来的 16bit 单声道 wav。"""
    count = max(1, int(24000 * seconds))
    return audio.write_wav(os.path.join(dirname, name), [0.0] * count, 24000)


class ReferenceTest(unittest.TestCase):
    def test_none_extra(self):
        self.assertEqual(Engine.reference(None), (None, None))

    def test_empty_audio_keeps_text(self):
        # 只有参考文本没有音频：调用方决定是报错还是忽略
        self.assertEqual(Engine.reference({"ref_audio": "  "}), (None, None))
        self.assertEqual(Engine.reference({"ref_audio": "", "ref_text": " 你好 "}), (None, "你好"))

    def test_existing_path(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = _touch(tmp)
            self.assertEqual(Engine.reference({"ref_audio": path}), (path, None))
            self.assertEqual(
                Engine.reference({"ref_audio": path, "ref_text": "稿子"}), (path, "稿子")
            )

    def test_missing_path(self):
        with tempfile.TemporaryDirectory() as tmp:
            ghost = os.path.join(tmp, "gone.wav")
            with self.assertRaises(EngineError) as ctx:
                Engine.reference({"ref_audio": ghost})
            self.assertIn("参考音频不存在", str(ctx.exception))


class BreezeCloneTest(unittest.TestCase):
    def test_request_overrides_options(self):
        with tempfile.TemporaryDirectory() as tmp:
            local = _touch(tmp, "local.wav")
            picked = _touch(tmp, "picked.wav")
            options = {"ref_audio": local, "ref_text": "旧的"}
            request, _ = breeze.build_request("你好", None, options, picked, "新的")
            self.assertEqual(request["ref_audio_path"], picked)
            self.assertEqual(request["ref_text"], "新的")

    def test_falls_back_to_options(self):
        with tempfile.TemporaryDirectory() as tmp:
            local = _touch(tmp, "local.wav")
            request, _ = breeze.build_request("你好", None, {"ref_audio": local, "ref_text": "旧的"})
            self.assertEqual(request["ref_audio_path"], local)
            self.assertEqual(request["ref_text"], "旧的")

    def test_ref_requires_pair(self):
        with tempfile.TemporaryDirectory() as tmp:
            local = _touch(tmp, "local.wav")
            with self.assertRaises(EngineError):
                breeze.build_request("你好", None, {}, local, "")

    def test_default_speaker_untouched(self):
        request, _ = breeze.build_request("你好", None, {})
        self.assertEqual(request["speaker"], "S0")
        self.assertNotIn("ref_audio_path", request)


class _FakeSpeaker:
    """只认两种前缀，模拟 ChatTTS 的两套解码器。"""

    def _decode(self, data):
        if data.startswith("emb-"):
            return [0.0, 1.0]
        raise ValueError("Corrupt input data")

    def decode_prompt(self, data):
        if data.startswith("smp-"):
            return "torch.Tensor"
        raise ValueError("shape header is not a 2D tensor")


class _FakeChat:
    def __init__(self):
        self.random_calls = 0
        self.audio_calls = 0
        self.speaker = _FakeSpeaker()
        self.infer_kwargs = None
        self.last_samples = []

    def sample_random_speaker(self):
        self.random_calls += 1
        return "emb-" + "x" * 70

    def sample_audio_speaker(self, samples):
        self.audio_calls += 1
        self.last_samples = samples
        return "smp-" + "y" * 70

    def infer(self, texts, **kwargs):
        self.infer_kwargs = kwargs
        return [[0.05] * 240]


class ChatTTSVoiceTest(unittest.TestCase):
    def _engine(self):
        engine = chattts.ChatTTSEngine(_cfg(engine="chattts"))
        engine.chat = _FakeChat()
        engine.spk_emb = ""
        return engine

    def test_random_voice(self):
        engine = self._engine()
        for voice in ("", "random", "DEFAULT", " none "):
            kind, data = engine._resolve_voice(voice)
            self.assertEqual(kind, "emb")
            self.assertTrue(data.startswith("emb-"))
        self.assertEqual(engine.chat.random_calls, 4)

    def test_embedding_passthrough(self):
        engine = self._engine()
        kind, data = engine._resolve_voice("emb-" + "z" * 80)
        self.assertEqual(kind, "emb")
        self.assertTrue(data.startswith("emb-"))
        self.assertEqual(engine.chat.random_calls, 0)

    def test_prompt_encoding_detected(self):
        # 用户把 spk_smp（prompt 编码）粘进音色框：必须认出来走 spk_smp
        engine = self._engine()
        kind, data = engine._resolve_voice("smp-" + "z" * 80)
        self.assertEqual(kind, "smp")
        self.assertTrue(data.startswith("smp-"))

    def test_garbage_voice_rejected(self):
        engine = self._engine()
        with self.assertRaises(EngineError) as ctx:
            engine._resolve_voice("q" * 80)
        self.assertIn("两种格式都对不上", str(ctx.exception))

    def test_unknown_voice(self):
        engine = self._engine()
        with self.assertRaises(EngineError) as ctx:
            engine._resolve_voice("张三")
        self.assertIn("认不出音色", str(ctx.exception))

    def test_wav_path_becomes_prompt_encoding(self):
        engine = self._engine()
        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(
            sys.modules, {"numpy": _FakeNumpy()}
        ):
            kind, data = engine._resolve_voice(_wav(tmp, "ref.wav"))
        self.assertEqual(kind, "smp")
        self.assertTrue(data.startswith("smp-"))
        self.assertEqual(engine.chat.audio_calls, 1)


class ChatTTSInferParamsTest(unittest.TestCase):
    """`spk_emb` / `spk_smp` 互斥：塞错一个就是 lzma Corrupt input data。"""

    def test_prompt_encoding_goes_to_spk_smp(self):
        params = chattts.build_infer_params("smp", "SMP", "参考文字", {})
        self.assertEqual(params["spk_smp"], "SMP")
        self.assertEqual(params["txt_smp"], "参考文字")
        self.assertNotIn("spk_emb", params)

    def test_empty_ref_text_omitted(self):
        params = chattts.build_infer_params("smp", "SMP", "   ", {})
        self.assertNotIn("txt_smp", params)

    def test_embedding_goes_to_spk_emb(self):
        params = chattts.build_infer_params("emb", "EMB", "不该出现", {})
        self.assertEqual(params["spk_emb"], "EMB")
        self.assertNotIn("spk_smp", params)
        self.assertNotIn("txt_smp", params)

    def test_speed_prompt_kept(self):
        params = chattts.build_infer_params("emb", "EMB", None, {"prompt": "[speed_3]"})
        self.assertEqual(params["prompt"], "[speed_3]")

    def test_clone_drops_speed_prompt(self):
        # [speed_5] 跟音频 prompt 打架：实测同一段 3 秒参考音频，
        # 带 prompt 只出 0.2 秒且几乎静音，不带能出 0.7 秒
        params = chattts.build_infer_params("smp", "SMP", "文字", {"prompt": "[speed_5]"})
        self.assertEqual(params["prompt"], "")

    def test_infinite_retry_disabled(self):
        # ChatTTS 的「空结果就重生成」是没有上限的自我递归（能转十六分钟再 RecursionError）
        for kind in ("emb", "smp"):
            params = chattts.build_infer_params(kind, "X", "文字", {})
            self.assertIs(params["ensure_non_empty"], False)


class ChatTTSCloneGuardTest(unittest.TestCase):
    """克隆路径的两个护栏：参考音频截断、生成不出声音时给一句人能行动的话。"""

    def test_reference_audio_truncated(self):
        engine = chattts.ChatTTSEngine(_cfg(engine="chattts"))
        engine.chat = _FakeChat()
        engine.spk_emb = ""
        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(
            sys.modules, {"numpy": _FakeNumpy()}
        ):
            # 6 秒 24kHz 参考音频；引擎只该把前 3 秒交给 sample_audio_speaker
            path = _wav(tmp, "long.wav", seconds=6.0)
            engine._resolve_voice(path)
        self.assertEqual(len(engine.chat.last_samples), int(chattts.CLONE_SECONDS * 24000))

    def test_silent_result_suggests_shorter_reference(self):
        hint = chattts.ChatTTSEngine._silent_hint("smp", ValueError("empty"))
        self.assertIn("3~10 秒", hint)
        self.assertIn("random", hint)
        self.assertIn("ValueError", hint)

    def test_silent_result_text_hint(self):
        hint = chattts.ChatTTSEngine._silent_hint("emb", None)
        self.assertIn("改短", hint)


class _FakeArray(list):
    def reshape(self, *shape):
        return self

    def __mul__(self, k):
        return _FakeArray(v * k for v in self)


class _FakeNumpy(types.ModuleType):
    """系统 python 没装 numpy，这里只实现引擎用到的那两个方法。"""

    def __init__(self):
        super().__init__("numpy")

    def asarray(self, obj, dtype=None):
        return _FakeArray(obj)


class _InferCodeParams:
    def __init__(self, **kwargs):
        self.kw = kwargs


class ChatTTSSynthesizeTest(unittest.TestCase):
    """完整跑一遍 synthesize：克隆音色必须走 `spk_smp`（就是会炸的那个 bug）。"""

    def _run(self, extra, voice=None):
        engine = chattts.ChatTTSEngine(_cfg(engine="chattts"))
        engine.chat = _FakeChat()
        engine.spk_emb = ""

        chat_cls = type(
            "Chat",
            (),
            {"InferCodeParams": _InferCodeParams, "RefineTextParams": _InferCodeParams},
        )
        fake_module = types.ModuleType("ChatTTS")
        fake_module.Chat = chat_cls

        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(
            sys.modules, {"numpy": _FakeNumpy(), "ChatTTS": fake_module}
        ):
            out = os.path.join(tmp, "out.wav")
            if extra and extra.get("ref_audio") == "REF":
                extra = dict(extra, ref_audio=_wav(tmp, "ref.wav"))
            result = engine.synthesize("你好", voice, 1.0, out, extra)
            self.assertTrue(os.path.isfile(result["audio_path"]))
            return engine.chat.infer_kwargs["params_infer_code"].kw

    def test_clone_audio_uses_spk_smp(self):
        kwargs = self._run({"ref_audio": "REF", "ref_text": "参考文字"})
        self.assertIn("spk_smp", kwargs)
        self.assertTrue(kwargs["spk_smp"].startswith("smp-"))
        self.assertEqual(kwargs["txt_smp"], "参考文字")
        self.assertNotIn("spk_emb", kwargs)

    def test_no_clone_uses_spk_emb(self):
        kwargs = self._run(None, voice="random")
        self.assertIn("spk_emb", kwargs)
        self.assertTrue(kwargs["spk_emb"].startswith("emb-"))
        self.assertNotIn("spk_smp", kwargs)


if __name__ == "__main__":
    unittest.main()
