"""Measuring how far an encode is from its source.

Two metrics have to agree. VMAF (the "neg" models, which don't reward sharpening)
models what a viewer sees. A perfect copy doesn't always score 100, so what counts is
how much worse than a perfect copy the encode scores. XPSNR stays close to the signal
and catches what VMAF forgives, like chroma errors and smoothed grain.
"""

import json
import math
import re
from collections.abc import Sequence
from dataclasses import dataclass
from pathlib import Path

from .source import Source
from .tools import DECODE, FFMPEG, Arg, ToolError, run


@dataclass(frozen=True)
class Limits:
    # Six points are about one just-noticeable difference
    vmaf_loss: float = 3.0
    # 99% of the frames lose less than this
    vmaf_loss_p99: float = 6.0
    xpsnr_luma: float = 40.0
    xpsnr_chroma: float = 38.0
    # The worst second of the file: broken or misaligned pictures are far below
    xpsnr_worst: float = 30.0

    def relaxed(self) -> "Limits":
        """For the finished file, whose score samples only predict."""
        return Limits(
            self.vmaf_loss + 0.5,
            self.vmaf_loss_p99 + 1.5,
            self.xpsnr_luma - 0.5,
            self.xpsnr_chroma - 0.5,
            self.xpsnr_worst,
        )


@dataclass(frozen=True)
class Frames:
    """Per-frame measurements; pooled only at the end, over all samples."""

    vmaf_loss: tuple[float, ...]
    xpsnr: tuple[tuple[float, float, float], ...]


@dataclass(frozen=True)
class Score:
    vmaf_loss: float
    vmaf_loss_p99: float
    xpsnr: tuple[float, float, float]
    xpsnr_worst: float

    def failures(self, limits: Limits) -> list[str]:
        out = []
        if self.vmaf_loss > limits.vmaf_loss:
            out.append(f"VMAF loss {self.vmaf_loss:.2f} > {limits.vmaf_loss}")
        if self.vmaf_loss_p99 > limits.vmaf_loss_p99:
            out.append(f"p99 VMAF loss {self.vmaf_loss_p99:.2f} > {limits.vmaf_loss_p99}")
        if self.xpsnr[0] < limits.xpsnr_luma:
            out.append(f"luma XPSNR {self.xpsnr[0]:.2f} < {limits.xpsnr_luma}")
        if min(self.xpsnr[1:]) < limits.xpsnr_chroma:
            out.append(f"chroma XPSNR {min(self.xpsnr[1:]):.2f} < {limits.xpsnr_chroma}")
        if self.xpsnr_worst < limits.xpsnr_worst:
            out.append(f"worst second XPSNR {self.xpsnr_worst:.2f} < {limits.xpsnr_worst}")
        return out

    def __str__(self) -> str:
        y, u, v = self.xpsnr
        return (
            f"VMAF -{self.vmaf_loss:.2f} (p99 -{self.vmaf_loss_p99:.2f}), "
            f"XPSNR {y:.1f}/{u:.1f}/{v:.1f} (worst second {self.xpsnr_worst:.1f})"
        )


def _mean_db(values: Sequence[float]) -> float:
    """Averages the error, not the decibels, so bad frames aren't hidden by good ones."""
    error = sum(10 ** (-v / 10) for v in values) / len(values)
    return -10 * math.log10(error)


def pool(parts: Sequence[Frames], fps: float) -> Score:
    losses = sorted(loss for part in parts for loss in part.vmaf_loss)
    if not losses:
        raise ValueError("nothing measured")
    second = max(1, round(fps))
    worst = math.inf
    for part in parts:
        luma = [x[0] for x in part.xpsnr]
        for i in range(0, max(1, len(luma) - second + 1), second):
            worst = min(worst, _mean_db(luma[i : i + second]))
    planes = [_mean_db([x[p] for part in parts for x in part.xpsnr]) for p in range(3)]
    return Score(
        vmaf_loss=sum(losses) / len(losses),
        vmaf_loss_p99=losses[min(len(losses) - 1, math.ceil(len(losses) * 0.99) - 1)],
        xpsnr=(planes[0], planes[1], planes[2]),
        xpsnr_worst=worst,
    )


def _read_vmaf(log: Path) -> list[float]:
    return [float(f["metrics"]["vmaf"]) for f in json.loads(log.read_text())["frames"]]


_XPSNR = re.compile(r"XPSNR y: *(\S+) +XPSNR u: *(\S+) +XPSNR v: *(\S+)")


def _read_xpsnr(log: Path) -> list[tuple[float, float, float]]:
    out = []
    for line in log.read_text().splitlines():
        m = _XPSNR.search(line)
        # The last line is the average
        if m and line.lstrip().startswith("n:"):
            # Identical frames are "inf"
            y, u, v = (min(float(g), 100.0) for g in m.groups())
            out.append((y, u, v))
    return out


def _measure(cmd: Sequence[Arg]) -> None:
    """libvmaf 3.0 very rarely corrupts its heap and aborts. That only costs a
    measurement, so it isn't worth giving up hours of encoding for."""
    for _ in range(2):
        try:
            run(cmd)
            return
        except ToolError:
            pass
    run(cmd)


def compare(
    src: Source,
    encoded: Path,
    work: Path,
    *,
    start: float | None = None,
    frames: int | None = None,
    subsample: int = 1,
    threads: int = 8,
) -> Frames:
    """Compares encoded to the source, or to `frames` of it from `start`.

    Frames are matched by number, never by time: one lost frame ruins the score."""
    model = "vmaf_v0.6.1neg"
    scale = ""
    if src.width > 2600:
        model = "vmaf_4k_v0.6.1neg"
    elif src.width < 1700:
        # The model is for 1080p on a TV: show it SD as a player would
        scale = "scale=1920:-2:flags=bicubic,"
    vmaf = f"libvmaf=model=version={model}:n_threads={threads}:n_subsample={subsample}:log_fmt=json"
    trim = f"trim=end_frame={frames}," if frames else ""
    # Relative names, in work: a path in a filter would need escaping
    graph = ";".join(
        [
            f"[0:{src.index}]{trim}format=yuv420p10le,settb=1/1000,setpts=N,split=2[r0][r2]",
            "[1:v:0]format=yuv420p10le,settb=1/1000,setpts=N,split=2[d1][d2]",
            f"[r0]{scale}split=3[c0][c1][c2]",
            f"[d1]{scale}null[e1]",
            f"[e1][c0]{vmaf}:log_path=vmaf.json[o0]",
            f"[c1][c2]{vmaf}:log_path=ceiling.json[o1]",
            "[d2][r2]xpsnr=stats_file=xpsnr.log[o2]",
        ]
    )
    seek = ["-ss", f"{start:.3f}"] if start is not None else []
    work.mkdir(parents=True, exist_ok=True)
    _measure(
        [
            *("env", "-C", work),
            *FFMPEG,
            *DECODE,
            *seek,
            *("-i", src.path.absolute()),
            *DECODE,
            *("-i", encoded.absolute(), "-filter_complex", graph),
            *("-map", "[o0]", "-map", "[o1]", "-map", "[o2]"),
            *("-fps_mode", "passthrough", "-f", "null", "-"),
        ]
    )
    ceiling = _read_vmaf(work / "ceiling.json")
    score = _read_vmaf(work / "vmaf.json")
    if len(ceiling) != len(score):
        raise ValueError(f"measured {len(score)} of {len(ceiling)} frames")
    return Frames(
        tuple(c - s for c, s in zip(ceiling, score, strict=True)),
        tuple(_read_xpsnr(work / "xpsnr.log")),
    )
