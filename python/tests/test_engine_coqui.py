"""Coqui 引擎的单元测试（不下载、不加载真模型）。

钉住「官方 HF 发布格式」这几件事：

* `coqui/XTTS-v2` 的四个必需文件（model.pth / config.json / vocab.json /
  speakers_xtts.pth）必须齐；缺了要说清缺哪个，不能糊成一句「不是 coqui 格式」；
* Git LFS 指针按**内容**判断，不按大小 —— `mel_stats.pth` 本来就只有 1067 字节；
* 出问题时给的是「怎么补下」的人话，不是 `UnpicklingError: invalid load key`。
"""

import os
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from tts_worker import hub_utils  # noqa: E402
from tts_worker.base import Config, EngineError  # noqa: E402
from tts_worker.engines import coqui  # noqa: E402

# 官方 hub API 给的文件清单（sizes 是真实大小，用于确认「小文件也可能不是指针」）
OFFICIAL = {
    "LICENSE.txt": 4014,
    "config.json": 4368,
    "dvae.pth": 64 * 1024,
    "hash.md5": 32,
    "mel_stats.pth": 1067,
    "model.pth": 64 * 1024,
    "speakers_xtts.pth": 64 * 1024,
    "vocab.json": 361219,
}

POINTER = b"version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 1867929118\n"


def _cfg(**options):
    return Config(
        model_id="xtts-v2",
        model_name="XTTS v2",
        engine="coqui",
        repo="coqui/XTTS-v2",
        sample_rate=24000,
        options=options,
        cache_dir=tempfile.mkdtemp(prefix="coqui-cache-"),
        out_dir=tempfile.mkdtemp(prefix="coqui-out-"),
    )


def _make_repo(root, *, sizes=None, skip=(), pointers=()):
    """按官方发布格式造一份权重目录（`pointers` 里的文件写成 LFS 指针）。"""
    sizes = dict(OFFICIAL if sizes is None else sizes)
    os.makedirs(os.path.join(root, "samples"), exist_ok=True)
    for name, size in sizes.items():
        if name in skip:
            continue
        with open(os.path.join(root, name), "wb") as fh:
            if name in pointers:
                fh.write(POINTER)
            else:
                fh.write(b"\0" * min(size, 4096))
    return root


class LayoutTest(unittest.TestCase):
    def test_official_layout_is_clean(self):
        root = _make_repo(tempfile.mkdtemp())
        self.assertEqual(coqui.layout_problems(root, "xtts-v2", "XTTS v2"), [])

    def test_missing_official_file_is_named(self):
        root = _make_repo(tempfile.mkdtemp(), skip=("vocab.json",))
        problems = coqui.layout_problems(root, "xtts-v2", "XTTS v2")
        self.assertEqual(len(problems), 1)
        self.assertIn("vocab.json", problems[0])
        self.assertIn("官方发布版", problems[0])

    def test_speakers_table_required_for_xtts(self):
        # 少了说话人表也能起模型，但内置 58 个音色全没了 —— 早期只查前两个文件，漏这个
        root = _make_repo(tempfile.mkdtemp(), skip=("speakers_xtts.pth",))
        self.assertIn("speakers_xtts.pth", coqui.layout_problems(root, "xtts-v2")[0])

    def test_lfs_pointer_detected_by_content(self):
        root = _make_repo(tempfile.mkdtemp(), pointers=("model.pth",))
        problems = coqui.layout_problems(root, "xtts-v2")
        self.assertEqual(len(problems), 1)
        self.assertIn("model.pth", problems[0])
        self.assertIn("Git LFS", problems[0])
        self.assertIn("指针", problems[0])

    def test_small_real_file_is_not_a_pointer(self):
        # mel_stats.pth 官方只有 1067 字节，按大小判会误报
        self.assertTrue(coqui.is_lfs_pointer(_write(tempfile.mkdtemp(), "x.pth", POINTER)))
        self.assertFalse(
            coqui.is_lfs_pointer(_write(tempfile.mkdtemp(), "mel_stats.pth", b"\0" * 1067))
        )

    def test_generic_coqui_repo_only_needs_ckpt_and_config(self):
        root = _make_repo(tempfile.mkdtemp(), skip=("vocab.json", "speakers_xtts.pth"))
        self.assertEqual(coqui.layout_problems(root, "some-coqui-model"), [])

    def test_generic_repo_reports_missing_checkpoint(self):
        root = _make_repo(tempfile.mkdtemp(), sizes={"config.json": 100})
        problems = coqui.layout_problems(root, "some-coqui-model")
        self.assertIn("缺权重文件", problems[0])

    def test_missing_dir(self):
        problems = coqui.layout_problems(os.path.join(tempfile.mkdtemp(), "nope"), "xtts-v2")
        self.assertTrue(problems and "不存在" in problems[0])


class PrefetchTest(unittest.TestCase):
    def test_incomplete_snapshot_explains_how_to_fix(self):
        root = _make_repo(tempfile.mkdtemp(), pointers=("model.pth",))
        with mock.patch.object(hub_utils, "snapshot", return_value=root):
            with self.assertRaises(EngineError) as ctx:
                coqui.CoquiEngine(_cfg()).prefetch()
        message = str(ctx.exception)
        self.assertIn("继续下载", message)
        self.assertIn("model.pth", message)
        self.assertNotIn("Traceback", message)

    def test_ready_snapshot_passes(self):
        root = _make_repo(tempfile.mkdtemp())
        with mock.patch.object(hub_utils, "snapshot", return_value=root):
            info = coqui.CoquiEngine(_cfg()).prefetch()
        self.assertEqual(info["structure"], "coqui")
        self.assertEqual(info["local_path"], root)
        self.assertGreater(info["files"], 0)

    def test_broken_snapshot_fails_before_importing_torch(self):
        # 加载路径也要先查布局：不能让用户看到 `invalid load key 'v'`
        root = _make_repo(tempfile.mkdtemp(), pointers=("model.pth",))
        engine = coqui.CoquiEngine(_cfg())
        with mock.patch.object(hub_utils, "snapshot", return_value=root):
            with self.assertRaises(EngineError) as ctx:
                engine.load()
        self.assertIn("Git LFS", str(ctx.exception))


def _write(root, name, payload):
    path = os.path.join(root, name)
    with open(path, "wb") as fh:
        fh.write(payload)
    return path


if __name__ == "__main__":
    unittest.main()
