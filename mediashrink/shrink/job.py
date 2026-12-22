"""One file from start to finish."""

import os
import shutil
import tempfile
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path

from .encode import Choice, Encoder, choose, encode, video_args, window_starts
from .quality import Limits, Score
from .remux import add_dynamic_metadata, mux, packet_times, source_rpu
from .source import Skip, Source, check_head, inspect, inspect_frames
from .verify import Mismatch, check_quality, check_structure

# In the file's own directory, so that the rename is atomic. Not a dotfile, which
# SMB hides; Jellyfin ignores the extension.
TEMP_SUFFIX = ".mediashrink-tmp"
# How often a finished encode that misses the limits is redone at a better setting
RETRIES = 2


@dataclass(frozen=True)
class Settings:
    encoder: Encoder
    preset: str
    limits: Limits
    min_saving: float
    min_bits_per_pixel: float
    work: Path
    threads: int
    # Where to write instead of replacing the original
    output: Path | None


@dataclass(frozen=True)
class Done:
    old_size: int
    new_size: int
    choice: Choice
    score: Score

    def __str__(self) -> str:
        return (
            f"{self.old_size / 1e9:.2f} GB -> {self.new_size / 1e9:.2f} GB "
            f"({1 - self.new_size / self.old_size:.0%} saved), {self.score}"
        )


def check(path: Path, settings: Settings) -> Source:
    """The cheap checks: raises Skip if there's no point in trying."""
    src = inspect(path)
    if src.bits_per_pixel < settings.min_bits_per_pixel:
        raise Skip(f"already small: {src.bits_per_pixel:.3f} bits per pixel")
    return src


def analyze(src: Source, settings: Settings, work: Path, log: Callable[[str], None]) -> Choice:
    check_head(src)
    starts = window_starts(src)
    inspect_frames(src, starts[:: max(1, len(starts) // 4)])
    return choose(
        *(src, settings.encoder, settings.preset, settings.limits, settings.min_saving, work, log)
    )


def _replace(src: Source, new: Path) -> None:
    """Swaps new in for the original, with its owner, mode and mtime.

    The mtime matters: tapemgr goes by it, so the tapes keep the original and don't
    store the new file."""
    temp = src.path.with_name(src.path.name + TEMP_SUFFIX)
    try:
        shutil.copyfile(new, temp)
        with temp.open("rb") as f:
            os.fsync(f.fileno())
        stat = src.path.stat()
        if (stat.st_size, stat.st_mtime_ns) != (src.size, src.mtime_ns):
            raise Mismatch("the original changed in the meantime")
        os.utime(temp, ns=(stat.st_atime_ns, stat.st_mtime_ns))
        temp.chmod(stat.st_mode & 0o7777)
        mine = temp.stat()
        if (mine.st_uid, mine.st_gid) != (stat.st_uid, stat.st_gid):
            os.chown(temp, stat.st_uid, stat.st_gid)
        temp.replace(src.path)
    finally:
        temp.unlink(missing_ok=True)


def process(path: Path, settings: Settings, log: Callable[[str], None]) -> Done:
    src = check(path, settings)
    settings.work.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="job-", dir=settings.work) as tmp:
        work = Path(tmp)
        # Before the search: it finds what Dolby Vision can't be kept
        rpu = source_rpu(src, work)
        choice = analyze(src, settings, work, log)
        times = packet_times(src.path, str(src.index))
        quality = choice.quality
        for attempt in range(RETRIES + 1):
            log(f"  encoding at {settings.encoder.name} {quality}")
            raw = work / ("video.hevc" if src.container == "mkv" else "video.mp4")
            encode(src, raw, video_args(src, settings.encoder, quality, settings.preset))
            video = add_dynamic_metadata(src, raw, rpu, work)
            new = work / f"new{src.path.suffix.lower()}"
            mux(src, video, times, new, work, f"{settings.encoder.name} {quality}")
            video.unlink()
            size = new.stat().st_size
            if size > src.size * (1 - settings.min_saving):
                raise Skip(f"saves too little: {size / src.size:.0%} of the size")
            check_structure(src, new, times, rpu, work)
            try:
                score = check_quality(src, new, settings.limits, work, settings.threads)
                break
            except Mismatch as e:
                quality -= 2
                if attempt == RETRIES or quality < settings.encoder.best:
                    raise Skip(f"the finished file is not close enough: {e}") from e
                log(f"  {e}: trying again")
        if settings.output is None:
            _replace(src, new)
        else:
            settings.output.mkdir(parents=True, exist_ok=True)
            shutil.move(new, settings.output / src.path.name)
        return Done(src.size, size, choice, score)
