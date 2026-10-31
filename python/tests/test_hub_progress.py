"""用真的 huggingface_hub 校验「替换全局 tqdm」这条进度回调路线。

不联网：只借 `huggingface_hub.file_download._get_progress_bar_context()` —— 它正是
`hf_hub_download()` 画下载条时走的那个函数。装好 hub 的机器上会真跑，没装的跳过。
"""

import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from tts_worker import hub_utils  # noqa: E402

try:
    from huggingface_hub import hf_hub_download
    from huggingface_hub import file_download as hub_file_download

    HAVE_HUB = True
except Exception:  # pragma: no cover - 没装 hub 的环境
    HAVE_HUB = False


@unittest.skipUnless(HAVE_HUB, "需要安装 huggingface_hub")
class HubProgressTest(unittest.TestCase):
    def setUp(self):
        self.events = []
        self._orig_emit = hub_utils.protocol._emit
        hub_utils.protocol._emit = self.events.append

    def tearDown(self):
        hub_utils.protocol._emit = self._orig_emit

    def test_patched_tqdm_counts_even_when_bars_are_disabled(self):
        tracker = hub_utils._Progress(total_bytes=100, files_total=1)
        previous = sys.modules["huggingface_hub.utils.tqdm"].tqdm
        try:
            with hub_utils._track_hub_progress(tracker) as tracked:
                self.assertTrue(tracked)
                # stderr 不是 tty（worker 里就是管道）时 hub 会关掉进度条，
                # 这时 tqdm 自己不再累加 n，进度全靠我们记的 _tts_done。
                with hub_file_download._get_progress_bar_context(
                    desc="model-00001-of-00002.safetensors",
                    log_level=40,
                    total=100,
                    name="huggingface_hub.http_get",
                ) as bar:
                    self.assertNotIsInstance(bar, type(previous))
                    bar.update(40)
                    snap = tracker.snapshot()
                    self.assertEqual(snap["done"], 40)
                    self.assertEqual(snap["total"], 100)
                    self.assertAlmostEqual(snap["percent"], 40.0)
                    bar.update(60)
                snap = tracker.snapshot()
                self.assertEqual(snap["done"], 100)
                self.assertEqual(snap["files_done"], 1)
        finally:
            # 出上下文必须换回去，不然同进程里别的库会拿到我们的子类
            self.assertIs(sys.modules["huggingface_hub.utils.tqdm"].tqdm, previous)

    def test_file_name_comes_from_the_bar(self):
        tracker = hub_utils._Progress(total_bytes=10, files_total=1)
        with hub_utils._track_hub_progress(tracker):
            with hub_file_download._get_progress_bar_context(
                desc="Downloading (incomplete total...)", log_level=40, total=10
            ) as bar:
                bar.update(5)
                self.assertEqual(tracker.snapshot()["file"], "Downloading (incomplete total...)")
                self.assertEqual(tracker.snapshot()["file_done"], 5)
                self.assertEqual(tracker.snapshot()["file_total"], 10)

    def test_tqdm_class_support_is_detected(self):
        # 0.3x 的 hf_hub_download() 不收 tqdm_class；老版本收。两种都要能用。
        self.assertEqual(
            hub_utils._accepts_tqdm_class(hf_hub_download),
            "tqdm_class" in __import__("inspect").signature(hf_hub_download).parameters,
        )


if __name__ == "__main__":
    unittest.main()
