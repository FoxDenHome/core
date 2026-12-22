import tempfile
import unittest
from pathlib import Path
from typing import Any

from shrink.encode import NVENC, WINDOW_FRAMES, WINDOWS, video_args, window_starts
from shrink.quality import Frames, Limits, pool
from shrink.remux import mp4_streams
from shrink.source import Source
from shrink.state import Entry, State


def source(duration: float) -> Source:
    video: dict[str, Any] = {"index": 0, "width": 1920, "height": 1080}
    return Source(Path("x.mkv"), "mkv", 1, 1, duration, [video], video, 24.0)


class Pooling(unittest.TestCase):
    def test_transparent(self) -> None:
        score = pool([Frames((1.0,) * 48, ((45.0, 46.0, 47.0),) * 48)], 24)
        self.assertEqual(score.failures(Limits()), [])
        self.assertAlmostEqual(score.xpsnr[0], 45.0)

    def test_one_broken_second_fails(self) -> None:
        good, bad = (45.0, 46.0, 47.0), (15.0, 46.0, 47.0)
        frames = Frames((0.5,) * 2424, (good,) * 1200 + (bad,) * 24 + (good,) * 1200)
        score = pool([frames], 24)
        self.assertAlmostEqual(score.xpsnr_worst, 15.0)
        self.assertTrue(any("worst second" in f for f in score.failures(Limits())))

    def test_bad_frames_are_not_averaged_away(self) -> None:
        score = pool([Frames((0.0,) * 95 + (20.0,) * 5, ((45.0, 45.0, 45.0),) * 100)], 24)
        self.assertEqual(score.vmaf_loss, 1.0)
        self.assertTrue(any("p99" in f for f in score.failures(Limits())))


class Windows(unittest.TestCase):
    def test_film(self) -> None:
        starts = window_starts(source(7200))
        self.assertEqual(len(starts), WINDOWS)
        self.assertGreater(starts[0], 60)
        self.assertLess(starts[-1], 7200 * 0.95)

    def test_short_clip_stays_inside(self) -> None:
        for duration in (1.0, 5.0, 30.0):
            starts = window_starts(source(duration))
            self.assertTrue(starts)
            if duration > 4:
                self.assertLessEqual(starts[-1] + WINDOW_FRAMES / 24, duration)


class Nvenc(unittest.TestCase):
    def test_chroma_location_is_kept(self) -> None:
        src = source(60)
        self.assertNotIn("-bsf:v", video_args(src, NVENC, 25, "slow"))
        src.video["chroma_location"] = "topleft"
        args = video_args(src, NVENC, 25, "slow")
        self.assertIn("hevc_metadata=chroma_sample_loc_type=2", args)


class Mp4(unittest.TestCase):
    def test_chapter_track_is_dropped(self) -> None:
        streams = [
            {"codec_type": "video"},
            {"codec_type": "data", "codec_tag_string": "text"},
            {"codec_type": "subtitle", "codec_tag_string": "tx3g"},
        ]
        self.assertEqual([s["codec_type"] for s in mp4_streams(streams)], ["video", "subtitle"])


class Remembering(unittest.TestCase):
    def test_changed_file_is_unknown(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state = State(Path(tmp) / "s.sqlite")
            state.record(Entry("/a", 10, 5, "done", "", 3))
            self.assertIsNotNone(state.known(Path("/a"), 10, 5))
            self.assertIsNone(state.known(Path("/a"), 11, 5))
