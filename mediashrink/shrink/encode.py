"""Encoding to HEVC Main 10, and finding the setting that loses nothing visible."""

import math
from collections.abc import Callable
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
from pathlib import Path

from .quality import Frames, Limits, Score, compare, pool
from .source import Skip, Source
from .tools import DECODE, FFMPEG, FFPROBE, lines, run

type Log = Callable[[str], None]


@dataclass(frozen=True)
class Encoder:
    name: str
    # Its quality scale (lower is better): where to start, and how far to go
    first: int
    best: int
    worst: int
    # Windows encoded at once while sampling
    parallel: int


X265 = Encoder("x265", first=18, best=12, worst=24, parallel=6)
NVENC = Encoder("nvenc", first=22, best=14, worst=30, parallel=3)
ENCODERS = {e.name: e for e in (X265, NVENC)}

# ffprobe's names for H.265's chroma_sample_loc_type
_CHROMA_LOCATIONS = ("left", "center", "topleft", "top", "bottomleft", "bottom")

WINDOWS = 10
WINDOW_FRAMES = 48


@dataclass(frozen=True)
class Choice:
    quality: int
    score: Score
    # Encoded size over source size, of the video in the samples
    ratio: float


def video_args(src: Source, encoder: Encoder, quality: int, preset: str) -> list[str]:
    gop = round(src.fps * 5)
    # Peaks an Apple TV (and level 5.1/4.1, High tier) is sure to take
    peak = 100_000 if src.width > 1950 else 50_000
    if encoder is NVENC:
        # NVENC can't be told where the chroma samples are (HDR has them top left)
        location = src.video.get("chroma_location")
        chroma: list[str] = []
        if location in _CHROMA_LOCATIONS:
            kind = _CHROMA_LOCATIONS.index(location)
            chroma = ["-bsf:v", f"hevc_metadata=chroma_sample_loc_type={kind}"]
        return [
            *("-c:v", "hevc_nvenc", "-preset", "p7", "-tune", "hq", "-profile:v", "main10"),
            *("-pix_fmt", "p010le", "-tier", "high", "-rc", "vbr", "-cq", str(quality)),
            *("-b:v", "0", "-maxrate", f"{peak}k", "-bufsize", f"{peak}k"),
            *("-spatial-aq", "1", "-temporal-aq", "1", "-rc-lookahead", "32"),
            *("-bf", "4", "-b_ref_mode", "middle", "-g", str(gop), "-a53cc", "1"),
            *chroma,
        ]
    params = [
        "log-level=error",
        "repeat-headers=1",
        "open-gop=0",
        f"keyint={gop}",
        "high-tier=1",
        f"vbv-maxrate={peak}",
        f"vbv-bufsize={peak}",
    ]
    if src.pq:
        params.append("hdr10-opt=1")
    return [
        *("-c:v", "libx265", "-preset", preset, "-crf", str(quality)),
        *("-profile:v", "main10", "-pix_fmt", "yuv420p10le", "-a53cc", "1"),
        # The RPUs are copied over bit by bit afterwards instead
        *("-dolbyvision", "0", "-x265-params", ":".join(params)),
    ]


def encode(
    src: Source,
    out: Path,
    args: list[str],
    *,
    start: float | None = None,
    frames: int | None = None,
) -> None:
    seek = ["-ss", f"{start:.3f}"] if start is not None else []
    count = ["-frames:v", str(frames)] if frames else []
    # MP4 keeps the timestamps we need for MP4 sources; raw HEVC is what
    # dovi_tool and mkvmerge take
    timing: list[str] = []
    if out.suffix == ".mp4":
        scale = str(src.video.get("time_base", "1/90000")).split("/")[-1]
        timing = ["-enc_time_base:v", "demux", "-video_track_timescale", scale, "-tag:v", "hvc1"]
    run(
        [
            *FFMPEG,
            *DECODE,
            *seek,
            *("-i", src.path, "-map", f"0:{src.index}"),
            *("-map_metadata", "-1", "-map_chapters", "-1"),
            *("-fps_mode", "passthrough"),
            *count,
            *args,
            *timing,
            out,
        ]
    )


def window_starts(src: Source) -> list[float]:
    """Spread over the film, without logos and most of the credits."""
    length = WINDOW_FRAMES / src.fps
    if src.duration < length * WINDOWS * 2:
        count = max(1, int(src.duration / (length * 2)))
        step = src.duration / count
        return [step * i for i in range(count)]
    first, last = src.duration * 0.03, src.duration * 0.93
    return [first + (last - first) * i / (WINDOWS - 1) for i in range(WINDOWS)]


def _packet_bytes(src: Source, start: float) -> int:
    end = start + WINDOW_FRAMES / src.fps
    total = 0
    cmd: list[str | Path] = [
        *FFPROBE,
        *("-select_streams", str(src.index)),
        *("-read_intervals", f"{start:.3f}%{end + 1:.3f}"),
        *("-show_entries", "packet=pts_time,size", "-of", "csv=p=0", src.path),
    ]
    for line in lines(cmd):
        pts, size = line.split(",")[:2]
        if pts != "N/A" and start <= float(pts) < end:
            total += int(size)
    return total


def choose(
    src: Source,
    encoder: Encoder,
    preset: str,
    limits: Limits,
    min_saving: float,
    work: Path,
    log: Log,
) -> Choice:
    """Finds the smallest encode within limits, or raises Skip if none saves enough."""
    starts = window_starts(src)
    source_bytes = sum(_packet_bytes(src, s) for s in starts)
    if source_bytes <= 0:
        raise Skip("could not sample the video's packets")

    def window(quality: int, i: int) -> tuple[int, Frames]:
        clip = work / f"w{i}.mkv"
        args = video_args(src, encoder, quality, preset)
        encode(src, clip, args, start=starts[i], frames=WINDOW_FRAMES)
        measured = compare(src, clip, work / f"m{i}", start=starts[i], frames=WINDOW_FRAMES)
        size = clip.stat().st_size
        clip.unlink()
        return size, measured

    def probe(quality: int) -> Choice:
        with ThreadPoolExecutor(encoder.parallel) as pool_:
            results = list(pool_.map(lambda i: window(quality, i), range(len(starts))))
        score = pool([m for _, m in results], src.fps)
        choice = Choice(quality, score, sum(s for s, _ in results) / source_bytes)
        bad = score.failures(limits)
        verdict = "ok" if not bad else "; ".join(bad)
        log(f"  {encoder.name} {quality}: {choice.ratio:.0%} of the video, {score}: {verdict}")
        return choice

    good: Choice | None = None
    low, high = encoder.best, encoder.worst
    quality = encoder.first
    while low <= high:
        choice = probe(quality)
        if choice.score.failures(limits):
            if choice.ratio > 1 - min_saving:
                # Good enough would be larger still
                raise Skip(
                    f"already efficient: {choice.ratio:.0%} of the size at {encoder.name} "
                    f"{quality}, and still visibly worse"
                )
            high = quality - 1
        else:
            good = choice
            low = quality + 1
        # Steps of three from the start, then what's left in between
        quality = math.ceil((max(low, quality - 5) + min(high, quality + 5)) / 2)
    if good is None:
        raise Skip(f"no {encoder.name} setting is close enough to the source")
    if good.ratio > 1 - min_saving:
        raise Skip(f"saves too little: {good.ratio:.0%} of the video's size")
    return good
