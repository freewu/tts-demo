"""worker 侧下载进度聚合的单元测试。

`_Progress` 要把「好几个文件各自的 tqdm」压成一条进度，并且带上
「文件 3/12」和「当前文件 + 它自己的体积/百分比」——UI 就是靠这几个字段
把下载提示画成 `3/12 文件 · 1.2 / 2.8 GiB · 42%` + 文件名两行的。
"""

import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from tts_worker import hub_utils, protocol  # noqa: E402


class FakeBar:
    """够用的 tqdm 替身：desc / n / total（可带 _tts_file / _tts_done / _tts_desc）。"""

    def __init__(self, desc="", total=0, n=0, file="", tts_done=None, tts_desc=""):
        self.desc = desc
        self.total = total
        self.n = n
        if file:
            self._tts_file = file
        if tts_done is not None:
            self._tts_done = tts_done
        if tts_desc:
            self._tts_desc = tts_desc


class ProgressTest(unittest.TestCase):
    def setUp(self):
        self.events = []
        self._orig = protocol._emit
        protocol._emit = self.events.append

    def tearDown(self):
        protocol._emit = self._orig

    def downloads(self):
        return [e for e in self.events if e.get("type") == "progress"]

    def test_reports_files_done_and_current_file(self):
        p = hub_utils._Progress(total_bytes=1000, files_total=12, interval=0)
        first = FakeBar("config.json", total=100, n=100)
        p.tick(first)
        p.close(first)

        big = FakeBar("model-00001-of-00002.safetensors", total=800, n=400)
        p.tick(big)

        last = self.downloads()[-1]
        self.assertEqual(last["files_done"], 1)
        self.assertEqual(last["files_total"], 12)
        self.assertEqual(last["file"], "model-00001-of-00002.safetensors")
        self.assertEqual(last["file_bytes"], 400)
        self.assertEqual(last["file_total_bytes"], 800)
        # 已完成 100 + 当前 400
        self.assertEqual(last["bytes"], 500)
        self.assertEqual(last["percent"], 50.0)

    def test_current_file_is_the_biggest_progress(self):
        p = hub_utils._Progress(total_bytes=0, files_total=2, interval=0)
        small = FakeBar("tokenizer.json", total=50, n=50)
        bigger = FakeBar("dvae.pth", total=1000, n=300)
        p.tick(small)
        p.tick(bigger)
        self.assertEqual(p.snapshot()["file"], "dvae.pth")

    def test_finish_always_reports_complete(self):
        p = hub_utils._Progress(total_bytes=0, files_total=1, interval=0)
        bar = FakeBar("model.pth", total=10, n=10)
        p.tick(bar)
        p.close(bar)
        p.finish()
        last = self.downloads()[-1]
        self.assertEqual(last["percent"], 100.0)
        self.assertEqual(last["files_done"], 1)

    def test_explicit_file_name_wins_over_desc(self):
        p = hub_utils._Progress(total_bytes=100, files_total=1, interval=0)
        # 新版 hub 的 desc 可能是「Downloading bytes」这种，真文件名走 _tts_file
        bar = FakeBar("Downloading bytes", total=100, n=100, file="model.pth")
        p.tick(bar)
        self.assertEqual(p.snapshot()["file"], "model.pth")

    def test_same_file_counts_once(self):
        # XET 路径会同一个文件开两条 bar（下载 + 落盘），不能当两个文件
        p = hub_utils._Progress(total_bytes=100, files_total=1, interval=0)
        first = FakeBar(total=100, n=100, file="model.pth")
        p.tick(first)
        p.close(first)
        again = FakeBar(total=100, n=100, file="model.pth")
        p.tick(again)
        p.close(again)
        snap = p.snapshot()
        self.assertEqual(snap["files_done"], 1)
        self.assertEqual(snap["done"], 100)

    def test_expect_fills_total_when_api_has_no_sizes(self):
        p = hub_utils._Progress(total_bytes=0, files_total=2, interval=0)
        p.expect("a.bin", 300)
        p.expect("b.bin", 700)
        self.assertEqual(p.snapshot()["total"], 1000)

    def test_parallel_bars_are_summed(self):
        # 并行下载时同时有好几条 bar：总字节数是它们之和，
        # 「当前文件」显示尾巴最长的那个（体积最大），不要一秒换一个名字。
        p = hub_utils._Progress(total_bytes=2000, files_total=4, interval=0)
        p.tick(FakeBar(total=900, n=300, file="big.safetensors"))
        p.tick(FakeBar(total=100, n=50, file="config.json"))
        snap = p.snapshot()
        self.assertEqual(snap["done"], 350)
        self.assertEqual(snap["files_active"], 2)
        self.assertEqual(snap["file"], "big.safetensors")
        self.assertEqual(snap["file_done"], 300)
        self.assertEqual(snap["file_total"], 900)
        self.assertEqual(snap["files_total"], 4)
        self.assertIn("2 个文件并行", self.downloads()[-1]["message"])

    def test_parallel_done_not_double_counted_on_close(self):
        p = hub_utils._Progress(total_bytes=1000, files_total=2, interval=0)
        first = FakeBar(total=400, n=400, file="a.bin")
        second = FakeBar(total=600, n=100, file="b.bin")
        p.tick(first)
        p.tick(second)
        p.close(first)
        self.assertEqual(p.snapshot()["done"], 500)
        # 第二个下完再关：已关掉的条按最大值计入，不会重复也不会丢
        second.n = 600
        p.tick(second)
        p.close(second)
        snap = p.snapshot()
        self.assertEqual(snap["done"], 1000)
        self.assertEqual(snap["files_done"], 2)
        self.assertEqual(snap["files_active"], 0)

    def test_disabled_bar_counts_with_own_counter(self):
        # stderr 不是 tty 时 tqdm 会 disable 自己，连 n 都不再加，desc 也不存；
        # 进度只能靠我们的子类记的 _tts_done / _tts_desc。
        p = hub_utils._Progress(total_bytes=100, files_total=1, interval=0)
        bar = FakeBar(total=100, n=0, tts_done=60, tts_desc="model.pth: ")
        p.tick(bar)
        snap = p.snapshot()
        self.assertEqual(snap["done"], 60)
        self.assertEqual(snap["file"], "model.pth")
        self.assertEqual(snap["file_done"], 60)

    def test_bar_done_prefers_own_counter(self):
        self.assertEqual(hub_utils._bar_done(FakeBar(n=10, tts_done=42)), 42)
        self.assertEqual(hub_utils._bar_done(FakeBar(n=10)), 10)
        self.assertEqual(hub_utils._bar_done(FakeBar(n=0, tts_done=-5)), 0)
        self.assertEqual(hub_utils._bar_done(object()), 0)

    def test_totals_accumulate_when_api_has_no_sizes(self):
        # 仓库没给文件体积时，总量按每条 bar 自己看到的 total 累加，
        # 不能拿其中一条的 total 当仓库总量（并行时同时有好几条）。
        p = hub_utils._Progress(total_bytes=0, files_total=0, interval=0)
        p.tick(FakeBar(total=300, n=300, file="a.bin"))
        p.tick(FakeBar(total=700, n=0, file="b.bin"))
        snap = p.snapshot()
        self.assertEqual(snap["total"], 1000)
        self.assertEqual(snap["done"], 300)
        self.assertEqual(snap["percent"], 30.0)


class AudioTest(unittest.TestCase):
    def test_read_wav_roundtrip(self):
        import tempfile

        from tts_worker import audio

        samples = [0.0, 0.5, -0.5, 0.25]
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "x.wav")
            audio.write_wav(path, samples, 16000)
            back = audio.read_wav(path)
        self.assertEqual(len(back), len(samples))
        for got, want in zip(back, samples):
            self.assertAlmostEqual(got, want, places=3)
        self.assertEqual(audio.duration_ms(back, 16000), 0)

    def test_wav_duration_reads_header(self):
        import tempfile

        from tts_worker import audio

        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "y.wav")
            audio.write_wav(path, [0.0] * 1000, 1000)
            self.assertEqual(audio.wav_duration_ms(path), 1000)
        self.assertEqual(audio.wav_duration_ms(os.path.join(tmp, "nope.wav")), 0)


class RegistryTest(unittest.TestCase):
    def test_coqui_engine_is_registered(self):
        from tts_worker.base import Config
        from tts_worker.engines import create

        cfg = Config(
            model_id="xtts-v2",
            model_name="XTTS v2",
            engine="coqui",
            repo="coqui/XTTS-v2",
            sample_rate=24000,
        )
        engine = create(cfg)
        self.assertEqual(engine.name, "coqui")
        # 没装 coqui-tts 时也要能构造实例（导入错误留到 load 时才报）
        self.assertIsNone(engine.tts)

    def test_coqui_model_names(self):
        from tts_worker.base import Config
        from tts_worker.engines.coqui import CoquiEngine

        cfg = Config(model_id="your-tts", model_name="YourTTS", engine="coqui")
        engine = CoquiEngine(cfg)
        self.assertEqual(
            engine._model_name(), "tts_models/multilingual/multi-dataset/your_tts"
        )
        cfg2 = Config(model_id="xtts-v2", model_name="XTTS", engine="coqui")
        self.assertEqual(
            CoquiEngine(cfg2)._model_name(), "tts_models/multilingual/multi-dataset/xtts_v2"
        )

    def test_coqui_import_error_points_at_torchcodec(self):
        from tts_worker.engines.coqui import _import_error

        # 普通缺包：只提示装 coqui extra，不提 torchcodec
        plain = _import_error(ImportError("No module named 'TTS'"))
        self.assertIn("coqui extra", plain)
        self.assertNotIn("torchcodec", plain)

        # torchaudio ≥2.9：要带出「重装依赖补 torchcodec」这条出路，而不是让用户降 torch
        hinted = _import_error(
            ImportError(
                "From PyTorch 2.9, the torchcodec library is required for audio IO, "
                "but it was not found in your environment."
            )
        )
        self.assertIn("torchcodec", hinted)
        self.assertIn("coqui-tts[codec]", hinted)

    # ---- HuggingFace 引擎：架构预检 -------------------------------------
    def _snapshot(self, config: dict, extra_files=()):
        import json
        import tempfile

        root = tempfile.mkdtemp(prefix="hf-snap-")
        if config is not None:
            with open(os.path.join(root, "config.json"), "w", encoding="utf-8") as fh:
                json.dump(config, fh)
        for name in extra_files:
            with open(os.path.join(root, name), "w", encoding="utf-8") as fh:
                fh.write("x = 1\n")
        return root

    def test_arch_problem_flags_unknown_model_type(self):
        from tts_worker.engines.hf import arch_problem

        root = self._snapshot(
            {
                "model_type": "breeze",
                "architectures": ["BreezeForConditionalGeneration"],
            }
        )
        msg = arch_problem(root, known={"llama", "qwen3", "vits"})
        self.assertIsNotNone(msg)
        # 三个关键信息都要给到：架构名、已装的 transformers、官方推理代码
        self.assertIn("model_type = breeze", msg)
        self.assertIn("BreezeForConditionalGeneration", msg)
        self.assertIn("transformers", msg)
        self.assertIn("breeze-tts", msg)
        self.assertIn("trust_remote_code", msg)

    def test_arch_problem_accepts_known_arch_and_remote_code(self):
        from tts_worker.engines.hf import arch_problem

        known = {"llama", "qwen3", "vits"}
        # 认识的架构：不拦
        self.assertIsNone(
            arch_problem(self._snapshot({"model_type": "llama"}), known=known)
        )
        # 不认识但仓库自带 modeling_*.py：trust_remote_code 能救，不拦
        self.assertIsNone(
            arch_problem(
                self._snapshot({"model_type": "breeze"}, ["modeling_breeze.py"]),
                known=known,
            )
        )
        # 不认识但 config 里有 auto_map：同上
        self.assertIsNone(
            arch_problem(
                self._snapshot(
                    {
                        "model_type": "breeze",
                        "auto_map": {"AutoModel": "modeling_breeze.Breeze"},
                    }
                ),
                known=known,
            )
        )
        # 没有 config.json：不下判断
        self.assertIsNone(arch_problem(self._snapshot(None), known=known))

    def test_arch_problem_appends_option_hint(self):
        from tts_worker.engines.hf import arch_problem

        msg = arch_problem(
            self._snapshot({"model_type": "breeze"}),
            known=set(),
            hint="换个模型试试",
        )
        self.assertIn("换个模型试试", msg)

    def test_coqui_language_prefers_cjk(self):
        from tts_worker.base import Config
        from tts_worker.engines.coqui import CoquiEngine, XTTS_LANGS

        engine = CoquiEngine(Config(model_id="xtts-v2", model_name="X", engine="coqui"))
        engine._langs = list(XTTS_LANGS)
        self.assertEqual(engine._pick_language("你好，世界"), "zh-cn")
        self.assertEqual(engine._pick_language("hello world"), "en")
        engine.cfg.options = {"language": "ja"}
        self.assertEqual(engine._pick_language("你好"), "ja")


if __name__ == "__main__":
    unittest.main()
