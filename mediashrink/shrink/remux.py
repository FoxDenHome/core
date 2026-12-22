"""Putting the new video where the old one was, with everything else untouched."""

from pathlib import Path
from typing import Any

from .source import MARK, Skip, Source
from .tools import FFMPEG, FFPROBE, lines, pipe, run, run_json


def packet_times(path: Path, stream: str) -> list[float]:
    """A video stream's presentation times in seconds, in display order."""
    cmd: list[str | Path] = [
        *FFPROBE,
        *("-select_streams", stream),
        *("-show_entries", "packet=pts_time", "-of", "csv=p=0", path),
    ]
    times = [line.split(",")[0] for line in lines(cmd)]
    if "N/A" in times:
        raise Skip("frames without timestamps")
    return sorted(float(t) for t in times if t)


def _annexb(path: Path, index: int) -> list[str | Path]:
    return [
        *FFMPEG,
        *("-i", path, "-map", f"0:{index}", "-c", "copy"),
        *("-bsf:v", "hevc_mp4toannexb", "-f", "hevc", "-"),
    ]


def extract_rpu(path: Path, index: int, out: Path, *, to_81: bool = False) -> None:
    mode = ["-m", "2"] if to_81 else []
    pipe(_annexb(path, index), ["dovi_tool", *mode, "extract-rpu", "-", "-o", out])


def extract_hdr10plus(path: Path, index: int, out: Path) -> None:
    pipe(_annexb(path, index), ["hdr10plus_tool", "extract", "-", "-o", out])


def source_rpu(src: Source, work: Path) -> Path | None:
    """The source's RPUs as they go into the new video, or None without Dolby Vision."""
    if not src.has_dovi:
        return None
    rpu = work / "source.rpu"
    if src.dovi_profile != 7:
        extract_rpu(src.path, src.index, rpu)
        return rpu
    original = work / "p7.rpu"
    extract_rpu(src.path, src.index, original)
    # A full enhancement layer has picture data that a single-layer HEVC can't
    # hold. A minimal one is empty: profile 8.1 says exactly the same.
    if "(MEL)" not in run(["dovi_tool", "info", "-s", original]):
        raise Skip("Dolby Vision profile 7 with a full enhancement layer (FEL)")
    extract_rpu(src.path, src.index, rpu, to_81=True)
    return rpu


def add_dynamic_metadata(src: Source, video: Path, rpu: Path | None, work: Path) -> Path:
    if src.has_hdr10plus:
        meta = work / "source.hdr10plus.json"
        extract_hdr10plus(src.path, src.index, meta)
        out = work / "hdr10plus.hevc"
        run(["hdr10plus_tool", "inject", "-i", video, "-j", meta, "-o", out])
        video.unlink()
        video = out
    if rpu is not None:
        out = work / "dovi.hevc"
        run(["dovi_tool", "inject-rpu", "-i", video, "--rpu-in", rpu, "-o", out])
        video.unlink()
        video = out
    return video


# mkvmerge -J's name of a track property, and the option that sets it
_VALUES = {
    "track_name": "--track-name",
    "cropping": "--cropping",
    "color_matrix_coefficients": "--color-matrix-coefficients",
    "color_range": "--color-range",
    "color_transfer_characteristics": "--color-transfer-characteristics",
    "color_primaries": "--color-primaries",
    "chroma_siting": "--chroma-siting",
    "max_content_light": "--max-content-light",
    "max_frame_light": "--max-frame-light",
    "chromaticity_coordinates": "--chromaticity-coordinates",
    "white_color_coordinates": "--white-color-coordinates",
    "max_luminance": "--max-luminance",
    "min_luminance": "--min-luminance",
}
_FLAGS = {
    "default_track": "--default-track-flag",
    "forced_track": "--forced-display-flag",
    "enabled_track": "--track-enabled-flag",
    "flag_hearing_impaired": "--hearing-impaired-flag",
    "flag_visual_impaired": "--visual-impaired-flag",
    "flag_text_descriptions": "--text-descriptions-flag",
    "flag_original": "--original-flag",
    "flag_commentary": "--commentary-flag",
}


_OLD_FONT_TYPES = {"application/x-truetype-font", "application/vnd.ms-opentype"}


def _track_options(props: dict[str, Any]) -> list[str]:
    out = ["--language", f"0:{props.get('language_ietf') or props.get('language') or 'und'}"]
    for key, option in _VALUES.items():
        if key in props:
            out += [option, f"0:{props[key]}"]
    for key, option in _FLAGS.items():
        if key in props:
            out += [option, f"0:{int(bool(props[key]))}"]
    if "default_duration" in props:
        out += ["--default-duration", f"0:{props['default_duration']}ns"]
    if "display_dimensions" in props:
        if props.get("display_unit", 0) == 3:
            # The dimensions are an aspect ratio
            out += ["--aspect-ratio", "0:" + str(props["display_dimensions"]).replace("x", "/")]
        else:
            out += ["--display-dimensions", f"0:{props['display_dimensions']}"]
    return out


def _mark_tags(note: str) -> str:
    return (
        '<?xml version="1.0"?>\n<Tags><Tag><Simple><Name>ENCODER_SETTINGS</Name>'
        f"<String>{MARK} {note}</String></Simple></Tag></Tags>\n"
    )


def _mux_mkv(
    src: Source, video: Path, times: list[float], out: Path, work: Path, note: str
) -> None:
    tracks = run_json(["mkvmerge", "-J", src.path])["tracks"]
    videos = [t for t in tracks if t["type"] == "video"]
    if len(videos) != 1:
        raise Skip("mkvmerge sees more than one video track")
    stamps = work / "timestamps.txt"
    stamps.write_text("# timestamp format v2\n" + "".join(f"{t * 1000:.6f}\n" for t in times))
    tags = work / "tags.xml"
    tags.write_text(_mark_tags(note))
    # mkvmerge writes either the old MIME types of fonts or the new ones: keep the source's
    types = {str(s.get("tags", {}).get("mimetype")) for s in src.streams}
    fonts = ["--enable-legacy-font-mime-types"] if types & _OLD_FONT_TYPES else []
    order = ",".join("0:0" if t is videos[0] else f"1:{t['id']}" for t in tracks)
    # 1 is "finished with warnings"; verify.py checks the result
    run(
        [
            *("mkvmerge", "--quiet", *fonts),
            *("-o", out, "--track-order", order),
            *("--timestamps", f"0:{stamps}", "--tags", f"0:{tags}"),
            *_track_options(videos[0]["properties"]),
            video,
            *("--no-video", src.path),
        ],
        ok=(0, 1),
    )


def _mux_mp4(src: Source, video: Path, out: Path, note: str) -> None:
    maps: list[str] = []
    for i, stream in enumerate(mp4_streams(src.streams)):
        old = int(stream["index"])
        if old == src.index:
            maps += ["-map", "0:v:0"]
            maps += [f"-metadata:s:{i}", f"handler_name={MARK} {note}"]
            flags = "+".join(k for k, v in stream.get("disposition", {}).items() if v)
            maps += [f"-disposition:{i}", flags or "0"]
        else:
            maps += ["-map", f"1:{old}"]
        # For every stream: the first one given turns off ffmpeg's own copying
        maps += [f"-map_metadata:s:{i}", f"1:s:{old}"]
    run(
        [
            *FFMPEG,
            # Or ffmpeg moves each input to start at zero, and with it the lip sync
            "-copyts",
            *("-i", video, "-i", src.path),
            *maps,
            *("-c", "copy"),
            *("-map_metadata", "1", "-map_chapters", "1", "-tag:v:0", "hvc1"),
            *("-movflags", "+faststart", "-f", "mp4", out),
        ]
    )


def mp4_streams(streams: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Without the text track that MP4 stores chapters in: ffmpeg writes its own."""
    return [
        s
        for s in streams
        if not (s["codec_type"] == "data" and s.get("codec_tag_string") == "text")
    ]


def mux(src: Source, video: Path, times: list[float], out: Path, work: Path, note: str) -> None:
    if src.container == "mkv":
        _mux_mkv(src, video, times, out, work, note)
    else:
        _mux_mp4(src, video, out, note)
