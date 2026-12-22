"""Encodes a generated clip with the real tools; skipped where they are missing."""

import os
import shutil
import tempfile
import unittest
from pathlib import Path

from shrink.encode import X265
from shrink.job import Settings, process
from shrink.quality import Limits
from shrink.remux import packet_times
from shrink.source import Skip, inspect
from shrink.tools import FFMPEG, run
from shrink.verify import Mismatch, check_quality, check_structure

TOOLS = ("ffmpeg", "ffprobe", "mkvmerge", "dovi_tool", "hdr10plus_tool")
# Generated noise compresses unlike any film
LOOSE = Limits(vmaf_loss=15, vmaf_loss_p99=30, xpsnr_luma=28, xpsnr_chroma=28, xpsnr_worst=20)
SRT = "1\n00:00:01,000 --> 00:00:02,000\nHello\n\n2\n00:00:03,000 --> 00:00:04,500\nWorld\n"
CHAPTERS = ";FFMETADATA1\ntitle=A Film\n" + "".join(
    f"[CHAPTER]\nTIMEBASE=1/1000\nSTART={a}\nEND={b}\ntitle={t}\n"
    for a, b, t in ((0, 2000, "One"), (2000, 6000, "Two"))
)


def quiet(_: str) -> None:
    pass


@unittest.skipIf(any(shutil.which(t) is None for t in TOOLS), "needs the media tools")
class EndToEnd(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name)

    def clip(self, name: str, subtitles: str) -> Path:
        (self.dir / "s.srt").write_text(SRT)
        (self.dir / "c.txt").write_text(CHAPTERS)
        out = self.dir / name
        picture = "testsrc2=s=640x360:r=24000/1001:d=6,noise=alls=6:allf=t"
        run(
            [
                *FFMPEG,
                *("-f", "lavfi", "-i", picture),
                *("-f", "lavfi", "-i", "sine=d=6"),
                *("-i", self.dir / "s.srt", "-i", self.dir / "c.txt"),
                *("-map", "0", "-map", "1", "-map", "2", "-map_metadata", "3"),
                *("-c:v", "libx264", "-qp", "8", "-pix_fmt", "yuv420p", "-c:a", "ac3"),
                *("-c:s", subtitles, "-metadata:s:a:0", "language=deu"),
                *("-metadata:s:s:0", "language=eng", "-shortest", out),
            ]
        )
        os.utime(out, (1_000_000_000, 1_000_000_000))
        out.chmod(0o640)
        return out

    def settings(self, output: Path | None = None) -> Settings:
        work = self.dir / "work"
        return Settings(X265, "ultrafast", LOOSE, 0.1, 0, work, 4, output)

    def check_replaced(self, path: Path) -> None:
        before = path.stat()
        done = process(path, self.settings(), quiet)
        after = path.stat()
        self.assertLess(after.st_size, before.st_size)
        self.assertEqual(done.new_size, after.st_size)
        self.assertEqual(after.st_mtime_ns, before.st_mtime_ns)
        self.assertEqual(after.st_mode, before.st_mode)
        self.assertEqual(list(path.parent.glob("*-tmp")), [])
        # Never a second generation
        with self.assertRaisesRegex(Skip, "already re-encoded"):
            inspect(path)

    def test_mkv(self) -> None:
        self.check_replaced(self.clip("film.mkv", "srt"))

    def test_mp4(self) -> None:
        self.check_replaced(self.clip("film.mp4", "mov_text"))

    def test_mp4_video_that_starts_late(self) -> None:
        # The audio starts at zero, so this offset is lip sync
        plain = self.clip("plain.mp4", "mov_text")
        path = self.dir / "film.mp4"
        run(
            [
                *(*FFMPEG, "-itsoffset", "0.04", "-i", str(plain), "-i", str(plain)),
                *("-map", "0:v", "-map", "1:a", "-c", "copy"),
                path,
            ]
        )
        self.assertGreater(packet_times(path, "0")[0], 0.03)
        self.check_replaced(path)
        self.assertGreater(packet_times(path, "0")[0], 0.03)

    def test_fonts(self) -> None:
        plain = self.clip("plain.mkv", "srt")
        font = self.dir / "a.ttf"
        font.write_bytes(b"not really a font")
        for mime in ("application/x-truetype-font", "font/ttf"):
            with self.subTest(mime):
                path = self.dir / "fonts.mkv"
                run(
                    [
                        *(*FFMPEG, "-i", str(plain), "-map", "0", "-c", "copy"),
                        *("-attach", str(font), "-metadata:s:t:0", f"mimetype={mime}"),
                        path,
                    ]
                )
                self.check_replaced(path)

    def test_output_leaves_the_original(self) -> None:
        path = self.clip("film.mkv", "srt")
        before = path.read_bytes()
        process(path, self.settings(self.dir / "out"), quiet)
        self.assertEqual(path.read_bytes(), before)
        self.assertTrue((self.dir / "out" / "film.mkv").exists())

    def test_interlaced_is_left_alone(self) -> None:
        path = self.clip("film.mkv", "srt")
        out = self.dir / "interlaced.mkv"
        run(
            [
                *FFMPEG,
                *("-i", path, "-vf", "setfield=tff", "-c:v", "libx264"),
                *("-qp", "8", "-flags", "+ildct+ilme", "-c:a", "copy", out),
            ]
        )
        with self.assertRaisesRegex(Skip, "interlaced"):
            process(out, self.settings(), quiet)

    def tampered(self, *args: str) -> tuple[Path, Path]:
        path = self.clip("film.mkv", "srt")
        out = self.dir / "tampered.mkv"
        run([*FFMPEG, "-i", path, *args, out])
        return path, out

    def structure(self, path: Path, new: Path) -> None:
        check_structure(inspect(path), new, packet_times(path, "0"), None, self.dir)

    HEVC = ("-map", "0", "-c", "copy", "-c:v", "libx265", "-preset", "ultrafast")

    def test_changed_audio_is_noticed(self) -> None:
        path, new = self.tampered(*self.HEVC, "-c:a", "ac3", "-b:a", "64k")
        with self.assertRaisesRegex(Mismatch, "stream 1: data changed"):
            self.structure(path, new)

    def test_lost_subtitles_are_noticed(self) -> None:
        path, new = self.tampered(*self.HEVC, "-map", "-0:s")
        with self.assertRaisesRegex(Mismatch, "2 streams instead of 3"):
            self.structure(path, new)

    def test_lost_chapters_are_noticed(self) -> None:
        path, new = self.tampered(*self.HEVC, "-map_chapters", "-1")
        with self.assertRaisesRegex(Mismatch, "chapters"):
            self.structure(path, new)

    def test_bad_picture_is_noticed(self) -> None:
        path, new = self.tampered(*self.HEVC, "-crf", "40")
        with self.assertRaisesRegex(Mismatch, "VMAF loss"):
            check_quality(inspect(path), new, Limits(), self.dir, 4)


if __name__ == "__main__":
    unittest.main()
