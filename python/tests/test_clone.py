"""克隆音色（参考音频）相关逻辑的单元测试。

三层各自钉一下：
* `Engine.reference()`：extra 里的 ref_audio / ref_text 怎么解析（不碰任何模型）；
* `breeze.build_request()`：请求里选的参考音频要压过 options 里写死的；
* `ChatTTSEngine._resolve_voice()` / `QwenTTSEngine`：音色参数的分派不依赖真模型。
"""

import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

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


class _FakeChat:
    def __init__(self):
        self.random_calls = 0

    def sample_random_speaker(self):
        self.random_calls += 1
        return "emb-" + "x" * 70


class ChatTTSVoiceTest(unittest.TestCase):
    def _engine(self):
        engine = chattts.ChatTTSEngine(_cfg(engine="chattts"))
        engine.chat = _FakeChat()
        engine.spk_emb = ""
        return engine

    def test_random_voice(self):
        engine = self._engine()
        for voice in ("", "random", "DEFAULT", " none "):
            self.assertTrue(engine._resolve_voice(voice).startswith("emb-"))
        self.assertEqual(engine.chat.random_calls, 4)

    def test_embedding_passthrough(self):
        engine = self._engine()
        emb = "y" * 80
        self.assertEqual(engine._resolve_voice(emb), emb)
        self.assertEqual(engine.chat.random_calls, 0)

    def test_unknown_voice(self):
        engine = self._engine()
        with self.assertRaises(EngineError) as ctx:
            engine._resolve_voice("张三")
        self.assertIn("认不出音色", str(ctx.exception))


if __name__ == "__main__":
    unittest.main()
