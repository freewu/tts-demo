"""多文件并行下载的单元测试（不联网）。

用假的 `huggingface_hub` 替身把「谁先下、几个一起下、进度怎么汇总、
失败了说什么」这些行为钉住；真 hub 的两种进度回调姿势都覆盖：

* 老/新版本 `hf_hub_download(tqdm_class=...)`；
* 0.3x 这种没有该参数、只能替换 `huggingface_hub.utils.tqdm.tqdm` 的。
"""

import os
import sys
import threading
import time
import types
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from tts_worker import hub_utils, protocol  # noqa: E402


class FakeTqdm:
    """够用的 tqdm 替身：只保留 total / desc / initial / update / close。"""

    def __init__(self, *args, **kwargs):
        self.total = kwargs.get("total") or 0
        self.desc = kwargs.get("desc", "")
        self.n = int(kwargs.get("initial") or 0)
        self.disable = bool(kwargs.get("disable"))

    def update(self, n=1):
        self.n += int(n or 0)
        return True

    def close(self):
        pass

    def refresh(self, *args, **kwargs):
        pass


def fake_tqdm_modules():
    """tqdm / tqdm.auto：`_TrackedTqdm.build()` 里会 `from tqdm.auto import tqdm`。"""
    pkg = types.ModuleType("tqdm")
    auto = types.ModuleType("tqdm.auto")
    auto.tqdm = FakeTqdm
    pkg.auto = auto
    return {"tqdm": pkg, "tqdm.auto": auto}


class FakeHub(types.ModuleType):
    """huggingface_hub 替身：按文件名睡一小会儿来观察并发。"""

    def __init__(self, sizes, delay=0.03, fail=(), tqdm_class=True, patchable=True):
        super().__init__("huggingface_hub")
        self.sizes = dict(sizes)
        self.delay = delay
        self.fail = set(fail)
        self.lock = threading.Lock()
        self.active = 0
        self.peak = 0
        self.started = []
        self.finished = []
        self.snapshot_calls = []
        self.probed = False
        if tqdm_class:
            self.hf_hub_download = self._download_with_tqdm_class
        else:
            self.hf_hub_download = self._download_without_tqdm_class
        if patchable:
            utils = types.ModuleType("huggingface_hub.utils")
            tqdm_mod = types.ModuleType("huggingface_hub.utils.tqdm")
            tqdm_mod.tqdm = FakeTqdm
            utils.tqdm = tqdm_mod.tqdm
            self.utils = utils
            self._tqdm_module = tqdm_mod

    def modules(self):
        mods = {"huggingface_hub": self}
        if getattr(self, "_tqdm_module", None) is not None:
            mods["huggingface_hub.utils"] = self.utils
            mods["huggingface_hub.utils.tqdm"] = self._tqdm_module
        return mods

    # --- 两种签名 ---------------------------------------------------
    def _download_with_tqdm_class(
        self, *, repo_id, filename, cache_dir=None, revision=None, tqdm_class=None
    ):
        bar_cls = tqdm_class
        self._run(filename, bar_cls)

    def _download_without_tqdm_class(self, *, repo_id, filename, cache_dir=None, revision=None):
        # 0.3x 的行为：自己从模块里拿 tqdm（我们替换的就是这个全局名字）
        mod = sys.modules.get("huggingface_hub.utils.tqdm")
        self._run(filename, getattr(mod, "tqdm", None))

    def _run(self, filename, bar_cls):
        with self.lock:
            self.active += 1
            self.peak = max(self.peak, self.active)
            self.started.append(filename)
        try:
            time.sleep(self.delay)
            if filename in self.fail:
                raise RuntimeError("连接被重置")
            if bar_cls is not None:
                total = self.sizes.get(filename, 0)
                bar = bar_cls(desc=filename, total=total, name="huggingface_hub.http_get")
                bar.update(total)
                bar.close()
            with self.lock:
                self.finished.append(filename)
        finally:
            with self.lock:
                self.active -= 1

    def snapshot_download(self, **kwargs):
        self.snapshot_calls.append(kwargs)
        if kwargs.get("local_files_only"):
            # 第一次是「已经下完了吗」的探测；之后是下完拼快照目录
            if not self.probed:
                self.probed = True
                raise FileNotFoundError("还没有下过")
            return "/cache/snapshot"
        return "/cache/snapshot"


class DownloadTest(unittest.TestCase):
    def setUp(self):
        self.events = []
        self._orig_emit = protocol._emit
        protocol._emit = self.events.append
        self._saved = {}

    def tearDown(self):
        protocol._emit = self._orig_emit
        for name, previous in self._saved.items():
            if previous is None:
                sys.modules.pop(name, None)
            else:
                sys.modules[name] = previous

    def install(self, hub):
        mods = fake_tqdm_modules()
        mods.update(hub.modules())
        for name, module in mods.items():
            self._saved.setdefault(name, sys.modules.get(name))
            sys.modules[name] = module

    def downloads(self):
        return [e for e in self.events if e.get("type") == "progress"]

    def run_snapshot(self, hub, plan, options=None):
        self.install(hub)
        with mock.patch.object(hub_utils, "plan_files", return_value=plan):
            return hub_utils.snapshot("org/repo", "/tmp/cache", options or {})

    # --- 并行 / 顺序 ------------------------------------------------
    def test_files_download_in_parallel(self):
        sizes = {f"f{i}.bin": 100 for i in range(6)}
        hub = FakeHub(sizes)
        path = self.run_snapshot(hub, list(sizes.items()))

        self.assertEqual(path, "/cache/snapshot")
        self.assertEqual(sorted(hub.finished), sorted(sizes))
        self.assertGreater(hub.peak, 1, "6 个文件应该有几个同时在下")
        self.assertLessEqual(hub.peak, hub_utils.DEFAULT_WORKERS)

        last = self.downloads()[-1]
        self.assertEqual(last["percent"], 100.0)
        self.assertEqual(last["files_done"], 6)
        self.assertEqual(last["bytes"], 600)

    def test_big_files_start_first(self):
        plan = [("small.json", 10), ("big.safetensors", 9 * 1024), ("mid.bin", 1024)]
        hub = FakeHub(dict(plan))
        self.run_snapshot(hub, plan, {"max_workers": 1})
        self.assertEqual(hub.started, ["big.safetensors", "mid.bin", "small.json"])

    def test_max_workers_option_caps_concurrency(self):
        sizes = {f"f{i}.bin": 10 for i in range(8)}
        hub = FakeHub(sizes)
        self.run_snapshot(hub, list(sizes.items()), {"max_workers": 2})
        self.assertEqual(hub.peak, 2)

    def test_env_var_caps_concurrency(self):
        sizes = {f"f{i}.bin": 10 for i in range(8)}
        hub = FakeHub(sizes)
        with mock.patch.dict(os.environ, {"TTS_DOWNLOAD_WORKERS": "3"}):
            self.run_snapshot(hub, list(sizes.items()))
        self.assertEqual(hub.peak, 3)

    def test_one_worker_is_serial(self):
        sizes = {f"f{i}.bin": 10 for i in range(4)}
        hub = FakeHub(sizes)
        self.run_snapshot(hub, list(sizes.items()), {"max_workers": 1})
        self.assertEqual(hub.peak, 1)

    # --- 进度回调 ---------------------------------------------------
    def test_global_tqdm_patch_covers_hub_without_tqdm_class(self):
        sizes = {"a.bin": 100, "b.bin": 200}
        hub = FakeHub(sizes, tqdm_class=False)
        self.run_snapshot(hub, list(sizes.items()), {"max_workers": 1})

        # 下完之后必须把 hub 里的 tqdm 换回去，别污染同进程的别的库
        self.assertIs(hub._tqdm_module.tqdm, FakeTqdm)
        last = self.downloads()[-1]
        self.assertEqual(last["files_done"], 2)
        self.assertEqual(last["bytes"], 300)
        self.assertEqual(last["percent"], 100.0)

    # --- 失败 -------------------------------------------------------
    def test_failure_names_the_file_and_hint(self):
        sizes = {"a.bin": 10, "bad.bin": 10, "c.bin": 10}
        hub = FakeHub(sizes, fail={"bad.bin"})
        with self.assertRaises(RuntimeError) as ctx:
            self.run_snapshot(hub, list(sizes.items()), {"max_workers": 1})
        message = str(ctx.exception)
        self.assertIn("bad.bin", message)
        self.assertIn("继续下载", message)
        self.assertIn("TTS_DOWNLOAD_WORKERS", message)
        self.assertNotIn("c.bin", message.split("\n")[0])

    # --- 没有文件清单 ----------------------------------------------
    def test_no_plan_falls_back_to_snapshot_download(self):
        hub = FakeHub({})
        path = self.run_snapshot(hub, [])
        self.assertEqual(path, "/cache/snapshot")
        # 第一次 local_files_only 探测 + 最后拼目录
        online = [c for c in hub.snapshot_calls if not c.get("local_files_only")]
        self.assertEqual(len(online), 1)
        self.assertEqual(online[0]["max_workers"], hub_utils.DEFAULT_WORKERS)


class WorkerCountTest(unittest.TestCase):
    def test_option_beats_env_and_is_clamped(self):
        with mock.patch.dict(os.environ, {"TTS_DOWNLOAD_WORKERS": "2"}):
            self.assertEqual(hub_utils.download_workers({"max_workers": 5}), 5)
            self.assertEqual(hub_utils.download_workers({}), 2)
        self.assertEqual(hub_utils.download_workers({"max_workers": 0}), 1)
        self.assertEqual(hub_utils.download_workers({"max_workers": 99}), hub_utils.MAX_WORKERS)
        self.assertEqual(hub_utils.download_workers({"max_workers": "abc"}), hub_utils.DEFAULT_WORKERS)


if __name__ == "__main__":
    unittest.main()
