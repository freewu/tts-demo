"""IndexTTS 2 引擎的单元测试（不下载、不加载真模型）。

钉住这几件事：

* 官方源码没放好时给的是「怎么放」的人话，而不是 `ImportError`；
* 权重目录按官方扁平布局检查：缺文件 / 缺目录 / Git LFS 指针都要点出来；
* 没有参考音频时明确拒绝（它没有内置说话人，全靠零样本克隆）；
* 源码目录的查找顺序：`TTS_INDEXTTS_SRC` > options.source_dir > `$TTS_HOME/runtime/index-tts`。
"""

import os
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from tts_worker import hub_utils  # noqa: E402
from tts_worker.base import Config, EngineError  # noqa: E402
from tts_worker.engines import indextts  # noqa: E402


def _cfg(**options):
    return Config(
        model_id="indextts-2",
        model_name="IndexTTS 2",
        engine="indextts",
        repo="IndexTeam/IndexTTS-2",
        sample_rate=22050,
        options=options,
        cache_dir=tempfile.mkdtemp(prefix="idx-cache-"),
        out_dir=tempfile.mkdtemp(prefix="idx-out-"),
    )


def _make_weights(root, *, sizes=None, skip=(), skip_dirs=()):
    """造一份官方扁平发布的权重目录。"""
    sizes = sizes or {}
    for name in indextts.REQUIRED_FILES:
        if name in skip:
            continue
        path = os.path.join(root, name)
        with open(path, "wb") as fh:
            fh.write(b"\0" * sizes.get(name, 64 * 1024))  # 真实权重几百 MB，这里够大就行
    for name in indextts.REQUIRED_DIRS:
        if name in skip_dirs:
            continue
        os.makedirs(os.path.join(root, name), exist_ok=True)
    return root


def _make_source(root):
    """造一份「官方源码」目录（只要标志文件在就算）。"""
    os.makedirs(os.path.join(root, "indextts"), exist_ok=True)
    with open(os.path.join(root, "indextts", "infer_v2.py"), "w", encoding="utf-8") as fh:
        fh.write("# stub\n")
    with open(os.path.join(root, "pyproject.toml"), "w", encoding="utf-8") as fh:
        fh.write("[project]\nname = \"indextts\"\n")
    return root


class SourceDirTest(unittest.TestCase):
    def test_env_var_wins(self):
        eng = indextts.IndexTTSEngine(_cfg(source_dir="/from/options"))
        with mock.patch.dict(os.environ, {"TTS_INDEXTTS_SRC": "/from/env"}, clear=False):
            # 返回值是 abspath：Windows 上 "/from/env" 会补成 "E:\\from\\env"
            self.assertEqual(eng.source_dir(), os.path.abspath("/from/env"))

    def test_option_then_tts_home(self):
        eng = indextts.IndexTTSEngine(_cfg(source_dir="/from/options"))
        env = {k: v for k, v in os.environ.items() if k != "TTS_INDEXTTS_SRC"}
        env.pop("TTS_HOME", None)
        with mock.patch.dict(os.environ, env, clear=True):
            self.assertEqual(eng.source_dir(), os.path.abspath("/from/options"))

        eng = indextts.IndexTTSEngine(_cfg())
        with mock.patch.dict(os.environ, {"TTS_HOME": "/data"}, clear=False):
            self.assertEqual(eng.source_dir(), os.path.join("/data", "runtime", "index-tts"))

    def test_missing_source_explains_how_to_get_it(self):
        eng = indextts.IndexTTSEngine(_cfg(source_dir=os.path.join(tempfile.mkdtemp(), "nope")))
        with self.assertRaises(EngineError) as ctx:
            eng.prefetch()
        message = str(ctx.exception)
        self.assertIn("infer_v2.py", message)
        self.assertIn("git clone", message)
        self.assertNotIn("Traceback", message)


class LayoutTest(unittest.TestCase):
    def test_official_layout_is_accepted(self):
        root = _make_weights(tempfile.mkdtemp())
        self.assertEqual(indextts._layout_problems(root), [])

    def test_missing_file_is_named(self):
        root = _make_weights(tempfile.mkdtemp(), skip=("s2mel.pth",))
        problems = indextts._layout_problems(root)
        self.assertEqual(len(problems), 1)
        self.assertIn("s2mel.pth", problems[0])
        self.assertIn("缺", problems[0])

    def test_missing_subdir_is_named(self):
        root = _make_weights(tempfile.mkdtemp(), skip_dirs=("qwen0.6bemo4-merge",))
        problems = indextts._layout_problems(root)
        self.assertEqual(len(problems), 1)
        self.assertIn("qwen0.6bemo4-merge", problems[0])

    def test_lfs_pointer_is_detected(self):
        # 只有 130 字节的 model.pth 是 Git LFS 指针，不是真权重
        root = _make_weights(tempfile.mkdtemp(), sizes={"gpt.pth": 130})
        problems = indextts._layout_problems(root)
        self.assertEqual(len(problems), 1)
        self.assertIn("gpt.pth", problems[0])
        self.assertIn("LFS", problems[0])

    def test_empty_file_is_detected(self):
        root = _make_weights(tempfile.mkdtemp(), sizes={"bpe.model": 0})
        self.assertIn("空文件", " ".join(indextts._layout_problems(root)))

    def test_missing_dir_reports_path(self):
        problems = indextts._layout_problems(os.path.join(tempfile.mkdtemp(), "nope"))
        self.assertEqual(len(problems), 1)
        self.assertIn("不存在", problems[0])


class PrefetchTest(unittest.TestCase):
    def test_prefetch_downloads_weights_only(self):
        src = _make_source(tempfile.mkdtemp())
        weights = _make_weights(tempfile.mkdtemp())
        eng = indextts.IndexTTSEngine(_cfg(source_dir=src))
        with mock.patch.object(hub_utils, "snapshot", return_value=weights) as snap:
            info = eng.prefetch()
        self.assertEqual(info["source"], src)
        self.assertEqual(info["weights"], weights)
        self.assertEqual(snap.call_count, 1)
        # 用的是清单里的 HF 仓库
        self.assertEqual(snap.call_args.args[0], "IndexTeam/IndexTTS-2")

    def test_prefetch_reports_incomplete_weights(self):
        src = _make_source(tempfile.mkdtemp())
        weights = _make_weights(tempfile.mkdtemp(), skip=("gpt.pth",))
        eng = indextts.IndexTTSEngine(_cfg(source_dir=src))
        with mock.patch.object(hub_utils, "snapshot", return_value=weights):
            with self.assertRaises(EngineError) as ctx:
                eng.prefetch()
        self.assertIn("gpt.pth", str(ctx.exception))
        self.assertIn("不完整", str(ctx.exception))


class SynthesizeTest(unittest.TestCase):
    def _engine(self, **options):
        src = _make_source(tempfile.mkdtemp())
        weights = _make_weights(tempfile.mkdtemp())
        eng = indextts.IndexTTSEngine(_cfg(source_dir=src, **options))
        eng._weight_dir = weights
        return eng

    def test_requires_reference_audio(self):
        eng = self._engine()
        eng.model = mock.Mock()
        with self.assertRaises(EngineError) as ctx:
            eng.synthesize("你好", "default", 1.0, os.path.join(eng.cfg.out_dir, "a.wav"), None)
        self.assertIn("参考音频", str(ctx.exception))
        eng.model.infer.assert_not_called()

    def test_missing_reference_file_is_reported(self):
        eng = self._engine()
        eng.model = mock.Mock()
        missing = os.path.join(tempfile.mkdtemp(), "gone.wav")
        with self.assertRaises(EngineError) as ctx:
            eng.synthesize("你好", "default", 1.0, os.path.join(eng.cfg.out_dir, "a.wav"),
                           {"ref_audio": missing})
        self.assertIn("参考音频不存在", str(ctx.exception))

    def test_calls_infer_with_clone_and_emotion(self):
        eng = self._engine()
        eng.model = mock.Mock()

        def fake_infer(**kwargs):
            # 引擎自己写 wav；这里写个 1 秒 22050Hz 的静音
            import wave
            with wave.open(kwargs["output_path"], "wb") as wf:
                wf.setnchannels(1)
                wf.setsampwidth(2)
                wf.setframerate(22050)
                wf.writeframes(b"\0\0" * 22050)

        eng.model.infer.side_effect = fake_infer
        ref = os.path.join(tempfile.mkdtemp(), "ref.wav")
        with open(ref, "wb") as fh:
            fh.write(b"RIFF")
        out = os.path.join(eng.cfg.out_dir, "a.wav")

        result = eng.synthesize("你好", "default", 1.0, out, {"ref_audio": ref, "emo_text": "高兴"})
        self.assertEqual(result["audio_path"], out)
        self.assertEqual(result["sample_rate"], 22050)
        self.assertGreater(result["duration_ms"], 900)

        kwargs = eng.model.infer.call_args.kwargs
        self.assertEqual(kwargs["spk_audio_prompt"], ref)
        self.assertEqual(kwargs["text"], "你好")
        self.assertTrue(kwargs["use_emo_text"])
        self.assertEqual(kwargs["emo_text"], "高兴")


class RegistryTest(unittest.TestCase):
    def test_engine_is_registered(self):
        from tts_worker import engines

        self.assertEqual(engines.available().get("indextts"), "tts_worker.engines.indextts:IndexTTSEngine")


if __name__ == "__main__":
    unittest.main()
