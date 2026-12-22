"""Proving that the new file has everything the old one had.

Audio, subtitles, attachments and chapters must be the same bytes at the same
times; the dynamic HDR metadata must be the same; the video must have the same
frames at the same times and still be within the quality limits, over the whole file.
"""

import hashlib
import json
from array import array
from collections import Counter
from pathlib import Path
from typing import Any

from .quality import Limits, Score, compare, pool
from .remux import extract_hdr10plus, extract_rpu, mp4_streams, packet_times
from .source import CLOSED_CAPTIONS, Source
from .tools import FFPROBE, lines, run_json

# Matroska's timestamps are in milliseconds, so rounding can move one by that much
TOLERANCE = 0.0021
# mkvmerge smooths the rounding of audio, which can add up to a bit more. Lip sync is
# off when it's ten times this.
AUDIO_TOLERANCE = 0.005


class Mismatch(Exception):
    """The new file differs in a way it must not. The original stays."""


class _Track:
    def __init__(self) -> None:
        self.digest = hashlib.sha256()
        self.times = array("d")
        self.packets = 0


def _tracks(path: Path, video: int) -> dict[int, _Track]:
    """The payload and times of every stream but the video, in one pass."""
    out: dict[int, _Track] = {}
    cmd: list[str | Path] = [
        *FFPROBE,
        *("-show_data_hash", "sha256"),
        *("-show_entries", "packet=stream_index,pts_time,data_hash", "-of", "csv=p=0", path),
    ]
    for line in lines(cmd):
        index, pts, data = line.split(",")[:3]
        if int(index) == video:
            continue
        track = out.setdefault(int(index), _Track())
        track.digest.update(data.encode())
        track.packets += 1
        if pts != "N/A":
            track.times.append(float(pts))
    return out


_STREAM_KEYS = (
    *("codec_type", "codec_name", "profile", "channels", "channel_layout"),
    *("sample_rate", "bits_per_raw_sample", "extradata_hash"),
)
_VIDEO_KEYS = (
    *("width", "height", "sample_aspect_ratio", "display_aspect_ratio", "color_range"),
    *("color_space", "color_transfer", "color_primaries", "chroma_location"),
)
_TAGS = ("language", "title", "filename", "mimetype")
# ISO 639-2 has two codes for some languages; mkvmerge writes the first
_LANGUAGES = {
    "sqi": "alb",
    "hye": "arm",
    "eus": "baq",
    "mya": "bur",
    "zho": "chi",
    "ces": "cze",
    "nld": "dut",
    "fra": "fre",
    "kat": "geo",
    "deu": "ger",
    "ell": "gre",
    "isl": "ice",
    "mkd": "mac",
    "mri": "mao",
    "msa": "may",
    "fas": "per",
    "ron": "rum",
    "slk": "slo",
    "bod": "tib",
    "cym": "wel",
}
# What a stream has when the file doesn't say, and players assume just that
_DEFAULTS: dict[str, tuple[Any, ...]] = {
    "color_range": (None, "tv"),
    "chroma_location": (None, "left", "unspecified"),
    "sample_aspect_ratio": (None, "1:1", "0:1"),
    "color_space": (None, "unknown"),
    "color_transfer": (None, "unknown"),
    "color_primaries": (None, "unknown"),
}


def _info(path: Path) -> dict[str, Any]:
    return run_json(
        [
            *FFPROBE,
            *("-show_streams", "-show_format", "-show_chapters"),
            *("-show_data_hash", "sha256", "-of", "json", path),
        ]
    )


def _same(key: str, a: Any, b: Any) -> bool:
    same = _DEFAULTS.get(key, ())
    return bool(a == b or (a in same and b in same))


def _tags(entry: dict[str, Any]) -> dict[str, Any]:
    tags = {str(k).lower(): v for k, v in entry.get("tags", {}).items()}
    if "language" in tags:
        tags["language"] = _LANGUAGES.get(tags["language"], tags["language"])
    return {k: tags.get(k) for k in _TAGS if tags.get(k) not in (None, "und", "")}


def _text_style(path: Path, index: int) -> bytes:
    """An MP4 text track's header, without the bitrate boxes (btrt) that every remux adds."""
    info = run_json(
        [
            *FFPROBE,
            *("-select_streams", str(index), "-show_entries", "stream=extradata"),
            *("-show_data", "-of", "json", path),
        ]
    )
    dump = str(info["streams"][0].get("extradata", ""))
    data = bytes.fromhex("".join(line[10:49] for line in dump.splitlines()))
    while data[-20:-12] == b"\0\0\0\x14btrt":
        data = data[:-20]
    return data


def _check_headers(src: Source, path: Path, old: dict[str, Any], new: dict[str, Any]) -> None:
    a, b = old["streams"], new["streams"]
    if src.container == "mp4":
        a, b = mp4_streams(a), mp4_streams(b)
    if len(a) != len(b):
        raise Mismatch(f"{len(b)} streams instead of {len(a)}")
    for x, y in zip(a, b, strict=True):
        name = f"stream {x['index']} ({x['codec_type']})"
        keys = _VIDEO_KEYS if x["index"] == src.index else _STREAM_KEYS
        for key in keys:
            if key == "extradata_hash" and x.get("codec_name") == "mov_text":
                if _text_style(src.path, x["index"]) != _text_style(path, y["index"]):
                    raise Mismatch(f"{name}: text style changed")
            elif not _same(key, x.get(key), y.get(key)):
                raise Mismatch(f"{name}: {key} {y.get(key)} instead of {x.get(key)}")
        if x.get("disposition") != y.get("disposition"):
            raise Mismatch(f"{name}: flags changed")
        if _tags(x) != _tags(y):
            raise Mismatch(f"{name}: tags {_tags(y)} instead of {_tags(x)}")

    chapters = [
        [(round(float(c["start_time"]), 2), _tags(c)) for c in info.get("chapters", [])]
        for info in (old, new)
    ]
    if chapters[0] != chapters[1]:
        raise Mismatch("chapters changed")
    if _tags(old["format"]) != _tags(new["format"]):
        raise Mismatch("title changed")
    if abs(float(old["format"]["duration"]) - float(new["format"]["duration"])) > 0.1:
        raise Mismatch("duration changed")


def _check_times(
    name: str,
    old: array[float] | list[float],
    new: array[float] | list[float],
    tolerance: float = TOLERANCE,
) -> None:
    if len(old) != len(new):
        raise Mismatch(f"{name}: {len(new)} timestamps instead of {len(old)}")
    worst = max((abs(a - b) for a, b in zip(old, new, strict=True)), default=0.0)
    if worst > tolerance:
        raise Mismatch(f"{name}: timestamps moved by {worst * 1000:.1f} ms")


def _static_hdr(path: Path, index: int) -> tuple[dict[str, dict[str, Any]], Counter[str]]:
    """The first frame's static HDR metadata, and which side data the first frames have."""
    info = run_json(
        [
            *FFPROBE,
            *("-select_streams", str(index), "-read_intervals", "%+#48"),
            *("-show_entries", "frame=pts:frame_side_data", "-of", "json", path),
        ]
    )
    seen: Counter[str] = Counter()
    static: dict[str, dict[str, Any]] = {}
    for frame in info.get("frames", []):
        for data in frame.get("side_data_list", []):
            kind = str(data["side_data_type"])
            seen[kind] += 1
            if kind in ("Mastering display metadata", "Content light level metadata"):
                static.setdefault(kind, data)
    return static, seen


def check_structure(
    src: Source, new: Path, times: list[float], rpu: Path | None, work: Path
) -> None:
    old_info, new_info = _info(src.path), _info(new)
    _check_headers(src, new, old_info, new_info)
    videos = [s for s in new_info["streams"] if s["codec_type"] == "video"]
    index = int(next(s for s in videos if s.get("codec_name") == "hevc")["index"])

    _check_times("video", times, packet_times(new, str(index)))

    old_tracks, new_tracks = _tracks(src.path, src.index), _tracks(new, index)
    pairs = zip(sorted(old_tracks.items()), sorted(new_tracks.items()), strict=False)
    if len(old_tracks) != len(new_tracks):
        raise Mismatch(f"{len(new_tracks)} tracks with data instead of {len(old_tracks)}")
    for (i, a), (_, b) in pairs:
        if a.packets != b.packets or a.digest.digest() != b.digest.digest():
            raise Mismatch(f"stream {i}: data changed ({b.packets}/{a.packets} packets)")
        audio = old_info["streams"][i]["codec_type"] == "audio"
        _check_times(f"stream {i}", a.times, b.times, AUDIO_TOLERANCE if audio else TOLERANCE)

    old_static, old_seen = _static_hdr(src.path, src.index)
    new_static, new_seen = _static_hdr(new, index)
    if old_static != new_static:
        raise Mismatch(f"HDR10 metadata {new_static} instead of {old_static}")
    if old_seen[CLOSED_CAPTIONS] != new_seen[CLOSED_CAPTIONS]:
        raise Mismatch("closed captions changed")

    if rpu is not None:
        out = work / "new.rpu"
        extract_rpu(new, index, out)
        if out.read_bytes() != rpu.read_bytes():
            raise Mismatch("Dolby Vision metadata changed")
        config = [d for d in videos[0].get("side_data_list", []) if "dv_profile" in d]
        if not config or config[0]["dv_profile"] != 8:
            raise Mismatch("not marked as Dolby Vision profile 8")
    if src.has_hdr10plus:
        out = work / "new.hdr10plus.json"
        extract_hdr10plus(new, index, out)
        a10, b10 = (
            json.loads(p.read_text())["SceneInfo"] for p in (work / "source.hdr10plus.json", out)
        )
        if a10 != b10:
            raise Mismatch("HDR10+ metadata changed")


def check_quality(src: Source, new: Path, limits: Limits, work: Path, threads: int) -> Score:
    """Compares every frame (VMAF: every fifth)."""
    score = pool([compare(src, new, work / "full", subsample=5, threads=threads)], src.fps)
    bad = score.failures(limits.relaxed())
    if bad:
        raise Mismatch("; ".join(bad))
    return score
