#!/usr/bin/env python3
"""Analyze a linescope capture and render a PNG overview of it.

Usage: linescope-report.py <capture.flac> [nominal volts]
Writes <capture>.png next to the FLAC and prints JSON on stdout:
  {"image": ..., "flac": ..., "caption": ..., "disturbed": bool, "events": [...]}

Only numpy and Pillow (the python3 on HA's PATH has them) plus ffmpeg for
decoding, so it runs from a shell_command. The FLAC carries the gains and the trigger offset
in its comment tag (written by the device into the WAV's INFO chunk).
"""
import json
import re
import subprocess
import sys
from collections.abc import Callable, Iterable
from pathlib import Path
from typing import TypedDict, TypeVar

import numpy as np
from numpy.typing import NDArray
from PIL import Image, ImageDraw, ImageFont

FloatArray = NDArray[np.float64]

# Thresholds roughly after IEEE 1159: sag/swell at 90 %/110 % of nominal
# cycle RMS, interruption below 10 %. A "transient" is any sample that
# differs from the same point one cycle earlier by more than TRANSIENT_V;
# clean mains stays around 1-2 V there, so 15 V is well clear of noise.
SAG, SWELL, INTERRUPT = 0.90, 1.10, 0.10
TRANSIENT_V = 15.0
FREQ_DEV_HZ = 0.5


class Meta(TypedDict):
    """What the FLAC's comment tag says about the capture."""

    gain_a: float
    gain_b: float
    invert_b: bool
    trigger: float | None


class Event(TypedDict):
    kind: str  # interruption, sag, swell, transient or frequency
    line: str  # L1 or L2
    start: float
    duration: float
    value: float
    unit: str  # V or Hz


class Analysis(TypedDict):
    rms_t: FloatArray
    rms: FloatArray
    freq_t: FloatArray
    freq: FloatArray
    dev_t: FloatArray
    dev: FloatArray
    events: list[Event]
    focus: float
    peak: float
    period: int


_Default = TypeVar("_Default", float, None)


def read_tags(path: Path) -> dict[str, str]:
    out = subprocess.run(
        ["ffprobe", "-v", "error", "-show_entries", "format_tags", "-of", "json", str(path)],
        capture_output=True, check=True, text=True,
    ).stdout
    return {k.lower(): v for k, v in json.loads(out).get("format", {}).get("tags", {}).items()}


def read_samples(path: Path) -> FloatArray:
    out = subprocess.run(
        ["ffmpeg", "-nostdin", "-loglevel", "error", "-i", str(path), "-f", "s32le", "-ac", "2", "-ar", "48000", "-"],
        capture_output=True, check=True,
    ).stdout
    return np.frombuffer(out, "<i4").reshape(-1, 2).astype(np.float64) / 2**31


def parse_comment(comment: str) -> Meta:
    # "... L1 (left) gain 318.0000 V, L2 (right) gain 324.0000 V, L2 not inverted. ... Trigger at 8.000 s."
    def num(pattern: str, default: _Default) -> float | _Default:
        m = re.search(pattern, comment)
        return float(m.group(1)) if m else default
    return {
        "gain_a": num(r"L1 \(left\) gain ([\d.]+)", 360.0),
        "gain_b": num(r"L2 \(right\) gain ([\d.]+)", 360.0),
        "invert_b": "L2 inverted" in comment,
        "trigger": num(r"Trigger at ([\d.]+) s", None),
    }


def zero_crossings(a: FloatArray) -> FloatArray:
    """Interpolated rising zero crossings (sample positions)."""
    i = np.where((a[:-1] < 0) & (a[1:] >= 0))[0]
    return i + a[i] / (a[i] - a[i + 1])


def analyze(x: FloatArray, fs: float, nominal: float, trigger: float | None) -> Analysis:
    n = len(x)
    cyc = int(round(fs / 60))  # noqa: RUF046 (fs may be a numpy float)
    # Cycle RMS every half cycle (the IEEE 1159 "Urms(1/2)" style), per channel
    half = cyc // 2
    starts = np.arange(0, n - cyc + 1, half)
    sq = np.concatenate([np.zeros((1, 2)), np.cumsum(x**2, axis=0)])
    rms = np.sqrt((sq[starts + cyc] - sq[starts]) / cyc)
    rms_t = (starts + cyc / 2) / fs

    # Frequency per cycle from whichever channel is alive
    live = int(np.argmax(rms.mean(axis=0)))
    zc = zero_crossings(x[:, live])
    if len(zc) > 2:
        per = np.diff(zc)
        ok = (per > fs / 70) & (per < fs / 50)
        freq_t, freq = (zc[1:][ok] / fs), (fs / per[ok])
    else:
        freq_t, freq = np.array([]), np.array([])

    # Deviation from the neighbouring cycles, max per 2 ms bin (sub-cycle
    # events). Taking the smaller of the differences to the cycle before and
    # after makes an impulse show up once (not again one cycle later) and
    # keeps sag edges out of it; those are the RMS trace's job.
    p = int(round(np.median(np.diff(zc)))) if len(zc) > 2 else cyc  # noqa: RUF046 (np.median is a numpy float)
    d = np.minimum(np.abs(x[p:-p] - x[:-2 * p]), np.abs(x[p:-p] - x[2 * p:]))
    b = int(fs * 0.002)
    m = len(d) // b
    dev = d[: m * b].reshape(m, b, 2).max(axis=1)
    dev_t = (np.arange(m) * b + b / 2 + p) / fs

    events: list[Event] = []

    def runs(mask: NDArray[np.bool_], t: FloatArray) -> list[tuple[float, float]]:
        """(start, end) times of consecutive True runs."""
        if not mask.any():
            return []
        e = np.diff(np.concatenate([[0], mask.astype(int), [0]]))
        return [(t[s], t[min(f, len(t)) - 1]) for s, f in zip(np.where(e == 1)[0], np.where(e == -1)[0])]

    for ch, name in ((0, "L1"), (1, "L2")):
        r = rms[:, ch]
        # One event per excursion; a sag that bottoms out below 10 % is an
        # interruption (so its edges don't turn into separate short sags)
        for low, mask in ((True, r < SAG * nominal), (False, r > SWELL * nominal)):
            for s, e in runs(mask, rms_t):
                sel = (rms_t >= s) & (rms_t <= e)
                v = float(r[sel].min() if low else r[sel].max())
                kind = ("interruption" if v < INTERRUPT * nominal else "sag") if low else "swell"
                events.append({"kind": kind, "line": name, "start": float(s), "duration": float(e - s + cyc / fs),
                               "value": v, "unit": "V"})
        for s, e in runs(dev[:, ch] > TRANSIENT_V, dev_t):
            sel = (dev_t >= s) & (dev_t <= e)
            events.append({"kind": "transient", "line": name, "start": float(s), "duration": float(e - s + b / fs),
                           "value": float(dev[sel, ch].max()), "unit": "V"})
    if len(freq):
        for s, e in runs(np.abs(freq - 60) > FREQ_DEV_HZ, freq_t):
            sel = (freq_t >= s) & (freq_t <= e)
            f = freq[sel]
            events.append({"kind": "frequency", "line": "L1" if live == 0 else "L2", "start": float(s),
                           "duration": float(e - s), "value": float(f[np.argmax(np.abs(f - 60))]), "unit": "Hz"})
    # Drop transients inside a bigger event on the same line (an
    # interruption's edges) so the list stays readable.
    big = [e for e in events if e["kind"] != "transient"]
    events = big + [
        e for e in events if e["kind"] == "transient" and not any(
            o["line"] == e["line"] and o["start"] - 0.05 <= e["start"] <= o["start"] + o["duration"] + 0.05 for o in big)
    ]
    events.sort(key=lambda e: e["start"])

    # Where to zoom: the worst event, else the trigger (the largest
    # sub-threshold deviation is just noise and only goes in the caption)
    peak = float(dev_t[np.argmax(dev.max(axis=1))])
    if events:
        sev = {"interruption": 4, "sag": 3, "swell": 3, "frequency": 2, "transient": 1}
        focus_ev = max(events, key=lambda e: (sev[e["kind"]], abs(e["value"] - (nominal if e["unit"] == "V" and e["kind"] != "transient" else 0))))
        focus = focus_ev["start"]
    else:
        focus = trigger if trigger is not None else peak

    return {
        "rms_t": rms_t, "rms": rms, "freq_t": freq_t, "freq": freq, "dev_t": dev_t, "dev": dev,
        "events": events, "focus": focus, "peak": peak, "period": p,
    }


# --- rendering ------------------------------------------------------------

# Dark theme (reference palette dark steps); mostly looked at on a phone at night
SURFACE = "#1a1a19"
TEXT = "#f0efec"
TEXT2 = "#c3c2b7"
MUTED = "#8a8984"
GRID = "#2c2c2a"
AXIS = "#4a4945"
SERIES = ("#3987e5", "#d95926")  # L1, L2 (reference categorical slots 1-2)
MARK = "#e66767"  # focus / threshold markers
TRIGGER = "#8a8984"
GHOST = "#3d3d3a"  # previous cycle behind the waveform zoom


def font(size: int) -> ImageFont.FreeTypeFont | ImageFont.ImageFont:
    try:
        return ImageFont.load_default(size=size)
    except TypeError:  # Pillow without FreeType
        return ImageFont.load_default()


def nice_ticks(lo: float, hi: float, target: float = 5) -> list[float]:
    span = hi - lo
    if span <= 0:
        return [lo]
    raw = span / target
    mag = 10 ** np.floor(np.log10(raw))
    step = min((s * mag for s in (1, 2, 2.5, 5, 10)), key=lambda s: abs(span / s - target))
    first = np.ceil(lo / step) * step
    return [float(v) for v in np.arange(first, hi + step * 1e-6, step)]


def fmt(v: float) -> str:
    v = v + 0.0  # no "-0"
    if abs(v) < 1e-9:
        return "0"
    return f"{v:.0f}" if abs(v - round(v)) < 1e-6 else (f"{v:.1f}" if abs(v * 10 - round(v * 10)) < 1e-6 else f"{v:.2f}")


class Panel:
    def __init__(
        self,
        draw: ImageDraw.ImageDraw,
        box: tuple[float, float, float, float],
        xlim: tuple[float, float],
        ylim: tuple[float, float],
        title: str,
        unit: str,
    ) -> None:
        self.d, self.box, self.xlim, self.ylim = draw, box, xlim, ylim
        self.labels: list[float] = []
        x0, y0, x1, y1 = box
        f, fs = font(17), font(14)
        draw.text((x0, y0 - 26), title, fill=TEXT, font=f)
        for v in nice_ticks(*ylim, target=4):
            y = self.y(v)
            draw.line((x0, y, x1, y), fill=GRID, width=1)
            draw.text((x0 - 8, y), fmt(v), fill=TEXT2, font=fs, anchor="rm")
        draw.text((x0 - 8, y0 - 26), unit, fill=MUTED, font=fs, anchor="ra")
        draw.line((x0, y1, x1, y1), fill=AXIS, width=1)

    def x(self, t: float) -> float:
        x0, _, x1, _ = self.box
        return x0 + (t - self.xlim[0]) / (self.xlim[1] - self.xlim[0]) * (x1 - x0)

    def y(self, v: float) -> float:
        _, y0, _, y1 = self.box
        return y1 - (v - self.ylim[0]) / (self.ylim[1] - self.ylim[0]) * (y1 - y0)

    def xticks(self, ticks: Iterable[float], label: Callable[[float], str]) -> None:
        _, _, _, y1 = self.box
        fs = font(14)
        for t in ticks:
            self.d.line((self.x(t), y1, self.x(t), y1 + 4), fill=AXIS)
            self.d.text((self.x(t), y1 + 7), label(t), fill=TEXT2, font=fs, anchor="ma")

    def vline(self, t: float, color: str, width: int = 1, dash: int | None = None) -> None:
        _, y0, _, y1 = self.box
        x = self.x(t)
        if dash:
            for y in range(int(y0), int(y1), dash * 2):
                self.d.line((x, y, x, min(y + dash, y1)), fill=color, width=width)
        else:
            self.d.line((x, y0, x, y1), fill=color, width=width)

    def hline(self, v: float, color: str, dash: int = 6) -> None:
        x0, _, x1, _ = self.box
        y = self.y(v)
        for x in range(int(x0), int(x1), dash * 2):
            self.d.line((x, y, min(x + dash, x1), y), fill=color, width=1)

    def line(self, t: FloatArray, v: FloatArray, color: str, width: int = 2) -> None:
        if len(t) < 2:
            return
        x0, y0, x1, y1 = self.box
        xs = np.clip((t - self.xlim[0]) / (self.xlim[1] - self.xlim[0]) * (x1 - x0) + x0, x0, x1)
        ys = np.clip(y1 - (v - self.ylim[0]) / (self.ylim[1] - self.ylim[0]) * (y1 - y0), y0, y1)
        # Min/max decimate to ~2 points per pixel so peaks survive
        cols = int(x1 - x0) * 2
        if len(xs) > cols * 2:
            k = len(xs) // cols
            m = k * cols
            xr, yr = xs[:m].reshape(cols, k), ys[:m].reshape(cols, k)
            lo, hi = yr.min(axis=1), yr.max(axis=1)
            xc = xr.mean(axis=1)
            pts = np.empty((cols * 2, 2))
            pts[0::2, 0], pts[1::2, 0] = xc, xc
            pts[0::2, 1], pts[1::2, 1] = lo, hi
        else:
            pts = np.column_stack([xs, ys])
        self.d.line([tuple(p) for p in pts], fill=color, width=width, joint="curve")

    def label_end(self, t: float, v: float, text: str, color: str) -> None:
        """Direct label at the right end of a line, in text ink with a colored key."""
        x1 = self.box[2]
        y = self.y(v)
        for other in self.labels:  # nudge apart instead of overprinting
            if abs(y - other) < 16:
                y = other + (16 if y >= other else -16)
        self.labels.append(y)
        self.d.line((x1 + 6, y, x1 + 18, y), fill=color, width=3)
        self.d.text((x1 + 22, y), text, fill=TEXT, font=font(14), anchor="lm")


def span(values: FloatArray, center: float | None, min_half: float) -> tuple[float, float]:
    """Y range centered-ish on the data, never tighter than +-min_half so noise isn't blown up."""
    lo, hi = float(np.nanmin(values)), float(np.nanmax(values))
    mid = center if center is not None else (lo + hi) / 2
    half = max(min_half, mid - lo, hi - mid) * 1.1
    return mid - half, mid + half


def render(
    path_png: Path, x: FloatArray, fs: float, a: Analysis, meta: Meta, title: str, subtitle: str, nominal: float
) -> None:
    W, H = 1400, 1180
    img = Image.new("RGB", (W, H), SURFACE)
    d = ImageDraw.Draw(img)
    L, R = 90, W - 90
    dur = len(x) / fs
    trig = meta["trigger"]

    d.text((L - 60, 26), title, fill=TEXT, font=font(26))
    d.text((L - 60, 62), subtitle, fill=TEXT2, font=font(16))
    # Legend
    lx = R - 150
    for i, name in enumerate(("L1", "L2")):
        d.line((lx + i * 80, 40, lx + i * 80 + 22, 40), fill=SERIES[i], width=3)
        d.text((lx + i * 80 + 28, 40), name, fill=TEXT, font=font(16), anchor="lm")
    # The zoom marker only shows when it isn't sitting on the trigger
    zoom_mark = trig is None or abs(a["focus"] - trig) > 1e-6
    tx = lx - 140 if zoom_mark else lx - 80
    d.line((tx, 32, tx, 48), fill=TRIGGER, width=2)
    d.text((tx + 8, 40), "trigger", fill=TEXT2, font=font(14), anchor="lm")
    if zoom_mark:
        d.line((lx - 60, 32, lx - 60, 48), fill=MARK, width=2)
        d.text((lx - 52, 40), "zoom", fill=TEXT2, font=font(14), anchor="lm")

    xt = nice_ticks(0, dur, 10)
    rel: Callable[[float], str] = (lambda t: f"{t - trig:+.0f}s" if abs(t - trig) > 1e-6 else "0") if trig is not None else (lambda t: f"{t:.0f}s")
    if trig is not None:
        xt = sorted({trig + k for k in range(int(-trig) - 1, int(dur - trig) + 2) if 0 <= trig + k <= dur})

    at: Callable[[float], str] = (lambda t: f"{t - trig:+.2f} s") if trig is not None else (lambda t: f"{t:.2f} s")

    def common(p: Panel) -> None:
        p.xticks(xt, rel)
        if trig is not None:
            p.vline(trig, TRIGGER, 2)
        if zoom_mark:
            p.vline(a["focus"], MARK, 1, dash=4)

    # 1. Cycle RMS
    p = Panel(d, (L, 130, R, 370), (0, dur), span(a["rms"], nominal, 6), "Cycle RMS (half-cycle steps)", "V")
    if p.ylim[0] < SAG * nominal:
        p.hline(SAG * nominal, MARK)
    if p.ylim[1] > SWELL * nominal:
        p.hline(SWELL * nominal, MARK)
    common(p)
    for ch in (1, 0):
        p.line(a["rms_t"], a["rms"][:, ch], SERIES[ch])
    for ch in (0, 1):
        p.label_end(dur, a["rms"][-1, ch], ("L1", "L2")[ch], SERIES[ch])

    # 2. Deviation from previous cycle
    devmax = float(a["dev"].max())
    p = Panel(d, (L, 430, R, 610), (0, dur), (0, max(TRANSIENT_V * 1.4, devmax * 1.1)),
              "Difference from neighbouring cycles (max per 2 ms)", "V")
    p.hline(TRANSIENT_V, MARK)
    common(p)
    for ch in (1, 0):
        p.line(a["dev_t"], a["dev"][:, ch], SERIES[ch], width=1)

    # 3. Frequency
    if len(a["freq"]):
        p = Panel(d, (L, 670, R, 800), (0, dur), span(a["freq"], 60.0, 0.15), "Frequency (per cycle)", "Hz")
        common(p)
        p.line(a["freq_t"], a["freq"], TEXT2)

    # 4. Waveform zoom: 6 cycles around the focus, previous cycle ghosted
    per = a["period"]
    c = int(a["focus"] * fs)
    s0, s1 = max(0, c - 2 * per), min(len(x), c + 4 * per)
    t = np.arange(s0, s1) / fs
    seg = x[s0:s1]
    ylim = span(seg, 0, nominal * 1.6)
    p = Panel(d, (L, 870, R, H - 60), (t[0], t[-1]), ylim,
              f"Waveform {'around ' + at(a['focus']) if a['events'] else 'at trigger'} (faint: one cycle earlier)", "V")
    ms = lambda tt: f"{(tt - a['focus']) * 1000:+.0f} ms" if abs(tt - a["focus"]) > 1e-9 else "0"
    p.xticks([a["focus"] + k / 1000 for k in nice_ticks((t[0] - a["focus"]) * 1000, (t[-1] - a["focus"]) * 1000, 10)], ms)
    p.vline(a["focus"], MARK if zoom_mark else TRIGGER, 1, dash=4)
    if s0 - per >= 0:
        ghost = x[s0 - per:s1 - per]
        for ch in (1, 0):
            p.line(t, ghost[:, ch], GHOST, width=2)
    for ch in (1, 0):
        p.line(t, seg[:, ch], SERIES[ch])
    for ch in (0, 1):
        p.label_end(t[-1], seg[-1, ch], ("L1", "L2")[ch], SERIES[ch])

    img.save(path_png, optimize=True)


def describe(e: Event) -> str:
    what = {"interruption": "Interruption", "sag": "Sag", "swell": "Swell", "transient": "Transient",
            "frequency": "Frequency excursion"}[e["kind"]]
    if e["kind"] == "transient":
        val = f"{e['value']:.0f} V off neighbouring cycles"
    elif e["unit"] == "Hz":
        val = f"{e['value']:.2f} Hz"
    else:
        val = f"{e['value']:.0f} V RMS"
    dur = f"{e['duration'] * 1000:.0f} ms" if e["duration"] < 1 else f"{e['duration']:.2f} s"
    return f"{what} on {e['line']}: {val}, {dur}"


def main() -> None:
    flac = Path(sys.argv[1])
    nominal = float(sys.argv[2]) if len(sys.argv) > 2 else 120.0
    tags = read_tags(flac)
    meta = parse_comment(tags.get("comment", ""))
    fs = 48000
    x = read_samples(flac)
    x[:, 0] *= meta["gain_a"]
    x[:, 1] *= meta["gain_b"] * (-1 if meta["invert_b"] else 1)

    trig = meta["trigger"]
    a = analyze(x, fs, nominal, trig)
    rel: Callable[[float], str] = (lambda t: f"{t - trig:+.2f} s") if trig is not None else (lambda t: f"{t:.2f} s")

    found = re.search(r"\((.+)\)\s*$", tags.get("title", ""))
    reason = found.group(1) if found else "manual"
    title = f"Line scope: {reason}"
    stats = (f"L1 {a['rms'][:, 0].min():.1f}-{a['rms'][:, 0].max():.1f} V, "
             f"L2 {a['rms'][:, 1].min():.1f}-{a['rms'][:, 1].max():.1f} V, "
             + (f"{a['freq'].min():.2f}-{a['freq'].max():.2f} Hz" if len(a["freq"]) else "no frequency lock"))
    if a["events"]:
        lines = [f"{rel(e['start'])}: {describe(e)}" for e in a["events"][:8]]
        if len(a["events"]) > 8:
            lines.append(f"... and {len(a['events']) - 8} more")
        verdict = "\n".join(lines)
    else:
        dmax = a["dev"].max()
        verdict = f"No disturbance found (largest cycle-to-cycle difference {dmax:.1f} V at {rel(a['peak'])})."

    png = flac.with_suffix(".png")
    render(png, x, fs, a, meta, title, f"{flac.stem}   ·   {stats}", nominal)
    caption = f"{title}\n{flac.stem}\n{stats}\n{verdict}"
    json.dump({
        "image": str(png), "flac": str(flac), "caption": caption[:1024],
        "disturbed": bool(a["events"]), "events": a["events"],
    }, sys.stdout)


if __name__ == "__main__":
    main()
