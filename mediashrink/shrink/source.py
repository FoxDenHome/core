"""What a media file contains, and whether it can be re-encoded without losing anything."""

from dataclasses import dataclass, field
from fractions import Fraction
from pathlib import Path
from typing import Any

from .tools import FFPROBE, lines, run_json

# Marks our own output (a video track tag in Matroska, the handler name in MP4),
# so that a file never goes through a second lossy generation even if the state is lost
MARK = "mediashrink"

CODECS = frozenset({"h264", "hevc", "vp9", "vc1", "mpeg2video"})
PIX_FMTS = frozenset({"yuv420p", "yuvj420p", "yuv420p10le"})
CONTAINERS = {".mkv": "mkv", ".mp4": "mp4", ".m4v": "mp4"}

HDR10PLUS = "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)"
DOVI_RPU = "Dolby Vision RPU Data"
DOVI_META = "Dolby Vision Metadata"
CLOSED_CAPTIONS = "ATSC A53 Part 4 Closed Captions"


class Skip(Exception):
    """The file is better left as it is; the message says why."""


@dataclass
class Source:
    path: Path
    container: str
    size: int
    mtime_ns: int
    duration: float
    # ffprobe's description of every stream, in order
    streams: list[dict[str, Any]]
    video: dict[str, Any]
    fps: float
    dovi_profile: int | None = None
    # Side data types seen on the sampled frames
    frame_side_data: set[str] = field(default_factory=set)

    @property
    def index(self) -> int:
        return int(self.video["index"])

    @property
    def width(self) -> int:
        return int(self.video["width"])

    @property
    def height(self) -> int:
        return int(self.video["height"])

    @property
    def pq(self) -> bool:
        return self.video.get("color_transfer") == "smpte2084"

    @property
    def has_dovi(self) -> bool:
        return self.dovi_profile is not None

    @property
    def has_hdr10plus(self) -> bool:
        return HDR10PLUS in self.frame_side_data

    @property
    def bits_per_pixel(self) -> float:
        """Of the whole file: an upper bound for the video."""
        pixels = self.width * self.height * self.fps * self.duration
        return self.size * 8 / pixels if pixels else 0.0


def _side_data(entry: dict[str, Any]) -> list[dict[str, Any]]:
    data = entry.get("side_data_list", [])
    return data if isinstance(data, list) else []


def _is_marked(stream: dict[str, Any]) -> bool:
    tags = stream.get("tags", {})
    return any(MARK in str(value) for value in tags.values())


def is_cover(stream: dict[str, Any]) -> bool:
    return bool(stream.get("disposition", {}).get("attached_pic"))


def inspect(path: Path) -> Source:
    """Reads only headers. Raises Skip for what must be left alone."""
    container = CONTAINERS.get(path.suffix.lower())
    if container is None:
        raise Skip(f"container {path.suffix or '?'} is not handled")
    stat = path.stat()
    if stat.st_nlink > 1:
        raise Skip("hard-linked: replacing it would not free anything")

    info = run_json(
        [*FFPROBE, "-show_streams", "-show_format", "-of", "json", path],
    )
    streams: list[dict[str, Any]] = info.get("streams", [])
    videos = [s for s in streams if s["codec_type"] == "video" and not is_cover(s)]
    if not videos:
        raise Skip("no video")
    if len(videos) > 1:
        raise Skip("several video tracks (dual-track Dolby Vision or multiple angles)")
    video = videos[0]
    if _is_marked(video):
        raise Skip("already re-encoded by mediashrink")
    codec = str(video.get("codec_name"))
    if codec not in CODECS:
        raise Skip(f"codec {codec} is not worth or not able to be re-encoded")
    if video.get("pix_fmt") not in PIX_FMTS:
        raise Skip(f"pixel format {video.get('pix_fmt')} would not survive in Main 10")
    if video.get("field_order", "progressive") not in ("progressive", "unknown"):
        raise Skip("interlaced")

    dovi: int | None = None
    for data in _side_data(video):
        if "dv_profile" in data:
            dovi = int(data["dv_profile"])
        elif "3D" in str(data.get("side_data_type")):
            raise Skip("stereoscopic video")
    if dovi is not None:
        if dovi not in (7, 8):
            raise Skip(f"Dolby Vision profile {dovi} has no HDR10 base layer")
        if container != "mkv":
            raise Skip("Dolby Vision in MP4 is not handled")

    duration = float(info["format"].get("duration", 0))
    fps = float(Fraction(video.get("avg_frame_rate", "0/1").replace("/0", "/1")))
    if duration <= 0 or fps <= 0:
        raise Skip("unknown duration or frame rate")
    return Source(
        path=path,
        container=container,
        size=stat.st_size,
        mtime_ns=stat.st_mtime_ns,
        duration=duration,
        streams=streams,
        video=video,
        fps=fps,
        dovi_profile=dovi,
    )


def _head_times(src: Source, entries: str, count: int) -> list[float]:
    cmd: list[str | Path] = [
        *FFPROBE,
        *("-select_streams", str(src.index), "-read_intervals", f"%+#{count}"),
        *("-show_entries", f"{entries}=pts_time", "-of", "csv=p=0", src.path),
    ]
    times = [line.split(",")[0] for line in lines(cmd)]
    return sorted(float(t) for t in times if t not in ("", "N/A"))


def check_head(src: Source) -> None:
    """A file cut in the middle of an open GOP starts with frames that nothing can
    decode, so the new file could never have the same frames."""
    packets = _head_times(src, "packet", 64)
    frames = _head_times(src, "frame", 64)
    # The last ones may still be waiting for others: compare the start only
    if packets[:16] != frames[:16]:
        raise Skip("the first frames can't be decoded")


def inspect_frames(src: Source, starts: list[float]) -> None:
    """Decodes a few frames at each start, for what only frames tell."""
    for start in starts:
        info = run_json(
            [
                *FFPROBE,
                *("-select_streams", str(src.index)),
                *("-read_intervals", f"{start:.3f}%+#24"),
                *("-show_entries", "frame=interlaced_frame:frame_side_data=side_data_type"),
                *("-of", "json"),
                src.path,
            ]
        )
        for frame in info.get("frames", []):
            if int(frame.get("interlaced_frame", 0)):
                raise Skip("interlaced")
            for data in _side_data(frame):
                src.frame_side_data.add(str(data.get("side_data_type")))
    if not src.has_dovi and src.frame_side_data & {DOVI_RPU, DOVI_META}:
        raise Skip("Dolby Vision metadata without a Dolby Vision configuration")
    if src.has_hdr10plus and src.container != "mkv":
        raise Skip("HDR10+ in MP4 is not handled")
    if src.has_hdr10plus and src.video["codec_name"] != "hevc":
        raise Skip("HDR10+ outside HEVC is not handled")
