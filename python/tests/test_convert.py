"""参考音频格式转换的单元测试。

story：用户在桌面壳里点「选择音频文件」，挑了个 m4a / mp3，入库前要先
转成 16bit PCM 单声道 wav —— 这里钉三件事：

* 多声道会混成单声道，采样率默认不动；
* 进度要按 protocol 的事件发出去（界面靠它显示「正在转换 …」）；
* 读不了的文件要说人话（不是抛个 struct.error 之类）。
"""

import os
import struct
import sys
import tempfile
import unittest
import wave

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from tts_worker import audio, convert, protocol  # noqa: E402


def _write_wav(path, samples, rate, channels=1, width=2):
    """写一个 wav（多声道时把同一段样本平铺到每个声道）。"""
    with wave.open(path, "wb") as wf:
        wf.setnchannels(channels)
        wf.setsampwidth(width)
        wf.setframerate(rate)
        frames = bytearray()
        for value in samples:
            clamped = max(-1.0, min(1.0, value))
            packed = struct.pack("<h", int(clamped * 32767))
            frames += packed * channels
        wf.writeframes(bytes(frames))


def _read_wav(path):
    with wave.open(path, "rb") as wf:
        channels = wf.getnchannels()
        width = wf.getsampwidth()
        rate = wf.getframerate()
        frames = wf.readframes(wf.getnframes())
    return channels, width, rate, frames


class ConvertTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="tts-convert-")
        self.events = []
        self._orig = protocol._emit
        protocol._emit = self.events.append

    def tearDown(self):
        protocol._emit = self._orig

    def path(self, name):
        return os.path.join(self.dir, name)

    def progress(self):
        return [e for e in self.events if e.get("type") == "progress"]

    def test_stereo_becomes_mono_16bit(self):
        src = self.path("stereo.wav")
        _write_wav(src, [0.5] * 4410, 22050, channels=2)
        dst = self.path("out.wav")

        data = convert.convert(src, dst)

        channels, width, rate, frames = _read_wav(dst)
        self.assertEqual(channels, 1, "参考音频要单声道")
        self.assertEqual(width, 2, "要 16bit PCM")
        self.assertEqual(rate, 22050, "没指定采样率时保持原样")
        self.assertEqual(len(frames) // 2, 4410, "混单声道不该缩短时长")
        self.assertEqual(data["sample_rate"], 22050)
        self.assertAlmostEqual(data["duration_ms"], 200, delta=5)
        self.assertEqual(data["bytes"], os.path.getsize(dst))

    def test_reports_progress(self):
        src = self.path("in.wav")
        _write_wav(src, [0.1] * 2205, 22050)
        convert.convert(src, self.path("out.wav"))

        events = self.progress()
        self.assertGreaterEqual(len(events), 2)
        self.assertTrue(all(e.get("stage") == "convert" for e in events))
        self.assertEqual(events[0]["percent"], 5.0)
        self.assertEqual(events[-1]["percent"], 100.0)
        self.assertIn("wav", events[-1]["message"])

    def test_resamples_when_asked(self):
        src = self.path("in.wav")
        _write_wav(src, [0.2] * 16000, 16000)
        dst = self.path("out.wav")

        data = convert.convert(src, dst, sample_rate=8000)

        _, _, rate, frames = _read_wav(dst)
        self.assertEqual(rate, 8000)
        self.assertEqual(len(frames) // 2, 8000, "重采样保持时长")
        self.assertEqual(data["sample_rate"], 8000)

    def test_missing_file(self):
        with self.assertRaises(convert.ConvertError) as ctx:
            convert.convert(self.path("nope.wav"), self.path("out.wav"))
        self.assertIn("找不到", str(ctx.exception))

    def test_empty_file(self):
        src = self.path("empty.wav")
        open(src, "wb").close()
        with self.assertRaises(convert.ConvertError) as ctx:
            convert.convert(src, self.path("out.wav"))
        self.assertIn("空", str(ctx.exception))

    def test_broken_wav_says_something_readable(self):
        src = self.path("broken.wav")
        with open(src, "wb") as handle:
            handle.write(b"RIFF....WAVEjunk")
        with self.assertRaises(convert.ConvertError) as ctx:
            convert.convert(src, self.path("out.wav"))
        self.assertIn("读不了", str(ctx.exception))

    def test_already_mono_wav_is_stable(self):
        """已经是 16bit 单声道 wav：转一遍除了 ±1 LSB 的量化误差，别的都不变。

        量化误差来自 audio.py 里「读 /32768、写 *32767」的老口径，
        跟这次转换无关，所以这里按差值比较而不是逐字节比。
        """
        src = self.path("in.wav")
        audio.write_wav(src, [0.3] * 1000, 24000)
        dst = self.path("out.wav")
        convert.convert(src, dst)

        sc, sw, sr, sframes = _read_wav(src)
        dc, dw, dr, dframes = _read_wav(dst)
        self.assertEqual((dc, dw, dr), (sc, sw, sr))
        a = struct.unpack("<%dh" % (len(sframes) // 2), sframes)
        b = struct.unpack("<%dh" % (len(dframes) // 2), dframes)
        self.assertEqual(len(a), len(b))
        self.assertTrue(all(abs(x - y) <= 1 for x, y in zip(a, b)))


if __name__ == "__main__":
    unittest.main()
