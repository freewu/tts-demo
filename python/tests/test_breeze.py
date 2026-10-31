"""Breeze TTS 2 引擎的单元测试（不碰 torch / 不联网）。

引擎本体要 CUDA + 10 GB 权重才能真跑，这里只钉住不需要模型也能验证的部分：
音色怎么映射成官方 request、官方代码目录怎么定位、zipball 怎么摊平。
"""

import io
import os
import sys
import tempfile
import unittest
import zipfile

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from tts_worker.base import Config, EngineError  # noqa: E402
from tts_worker.engines import breeze  # noqa: E402


def _cfg(**kwargs):
    return Config(model_id="breeze-tts-2", model_name="BreezeTTS 2", engine="breeze", **kwargs)


class SpeakerTest(unittest.TestCase):
    def test_looks_like_speaker(self):
        self.assertTrue(breeze.looks_like_speaker("S0"))
        self.assertTrue(breeze.looks_like_speaker("[S12]"))
        # 少了数字 / 不是 speaker 形式的一律当音色描述
        self.assertFalse(breeze.looks_like_speaker("S"))
        self.assertFalse(breeze.looks_like_speaker("温暖的女声"))


class RequestTest(unittest.TestCase):
    def test_default_speaker(self):
        request, notes = breeze.build_request("你好", None, {})
        self.assertEqual(request["speaker"], "S0")
        self.assertNotIn("instruction", request)
        self.assertNotIn("ref_audio_path", request)
        self.assertEqual(notes, [])

    def test_voice_as_speaker(self):
        request, _ = breeze.build_request("你好", "[S3]", {})
        self.assertEqual(request["speaker"], "S3")

    def test_voice_as_instruction(self):
        request, notes = breeze.build_request("你好", "一位温柔的女声", {})
        self.assertEqual(request["instruction"], "一位温柔的女声")
        self.assertEqual(request["speaker"], "S0")
        self.assertEqual(len(notes), 1)

    def test_default_voice_keeps_option_instruction(self):
        # UI 默认的 voice id（default）不能盖掉 options 里的 instruction
        request, notes = breeze.build_request(
            "你好", "default", {"instruction": "Speak slowly"}
        )
        self.assertEqual(request["instruction"], "Speak slowly")
        self.assertEqual(request["speaker"], "S0")
        self.assertEqual(notes, [])

    def test_option_speaker_overrides_default(self):
        request, _ = breeze.build_request("你好", None, {"speaker": "S7"})
        self.assertEqual(request["speaker"], "S7")

    def test_ref_audio_needs_transcript(self):
        with self.assertRaises(EngineError) as ctx:
            breeze.build_request("你好", None, {"ref_audio": "a.wav"})
        self.assertIn("必须成对", str(ctx.exception))

    def test_ref_audio_must_exist(self):
        missing = os.path.join(tempfile.mkdtemp(), "nope.wav")
        with self.assertRaises(EngineError) as ctx:
            breeze.build_request("你好", None, {"ref_audio": missing, "ref_text": "参考"})
        self.assertIn("参考音频不存在", str(ctx.exception))

    def test_ref_audio_pair(self):
        ref = os.path.join(tempfile.mkdtemp(), "ref.wav")
        with open(ref, "wb") as fh:
            fh.write(b"RIFF")
        request, _ = breeze.build_request(
            "你好", None, {"ref_audio": ref, "ref_text": "参考音频的稿子"}
        )
        self.assertEqual(request["ref_audio_path"], ref)
        self.assertEqual(request["ref_text"], "参考音频的稿子")


class CodeDirTest(unittest.TestCase):
    def test_explicit_code_dir(self):
        cfg = _cfg(cache_dir="/tmp/root/cache/hf", options={"code_dir": "~/breeze-tts"})
        self.assertEqual(breeze.code_dir_of(cfg), os.path.abspath(os.path.expanduser("~/breeze-tts")))

    def test_default_code_dir_sits_next_to_cache(self):
        cache = os.path.join("/tmp", "root", "cache", "hf")
        cfg = _cfg(cache_dir=cache)
        # 期望值也跟着 abspath 走：Windows 上 "/tmp/..." 会被补成 "E:\\tmp\\..."
        self.assertEqual(
            breeze.code_dir_of(cfg),
            os.path.join(os.path.dirname(os.path.abspath(cache)), "breeze-tts"),
        )

    def test_has_code(self):
        root = tempfile.mkdtemp()
        self.assertFalse(breeze.has_code(root))
        with open(os.path.join(root, "infer.py"), "w", encoding="utf8") as fh:
            fh.write("")
        self.assertFalse(breeze.has_code(root))  # 还缺 breeze_infer/
        os.makedirs(os.path.join(root, "breeze_infer"))
        self.assertTrue(breeze.has_code(root))

    def test_fetch_code_skips_download_when_present(self):
        root = tempfile.mkdtemp()
        os.makedirs(os.path.join(root, "breeze_infer"))
        with open(os.path.join(root, "infer.py"), "w", encoding="utf8") as fh:
            fh.write("")

        def boom(*args, **kwargs):  # 走到网络就说明没短路，直接失败
            raise AssertionError("不该联网")

        original = breeze.urllib.request.urlopen
        breeze.urllib.request.urlopen = boom
        try:
            self.assertEqual(breeze.fetch_code(root), root)
        finally:
            breeze.urllib.request.urlopen = original


class UnzipTest(unittest.TestCase):
    def test_unzip_flattens_github_zipball(self):
        buffer = io.BytesIO()
        with zipfile.ZipFile(buffer, "w") as zf:
            zf.writestr("breeze-tts-main/infer.py", "print('hi')")
            zf.writestr("breeze-tts-main/breeze_infer/__init__.py", "")
            zf.writestr("breeze-tts-main/models/breeze.py", "class M: pass")
            zf.writestr("breeze-tts-main/.gitattributes", "x")

        dest = os.path.join(tempfile.mkdtemp(), "breeze-tts")
        breeze._unzip_to(buffer.getvalue(), dest)

        self.assertTrue(breeze.has_code(dest))
        self.assertTrue(os.path.isfile(os.path.join(dest, "models", "breeze.py")))
        # 点开头的文件跳过
        self.assertFalse(os.path.exists(os.path.join(dest, ".gitattributes")))


if __name__ == "__main__":
    unittest.main()
