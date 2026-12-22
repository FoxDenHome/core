#!/usr/bin/env python3
"""Re-encodes films and shows to HEVC where that saves space without a visible loss.

  mediashrink.py scan PATH...              what would be tried, from headers only
  mediashrink.py analyze PATH...           find each file's setting from samples; writes nothing
  mediashrink.py run --output DIR PATH...  write the new files to DIR
  mediashrink.py run --replace PATH...     replace the originals
  mediashrink.py status                    what was done so far

Only the video changes. Audio (Atmos, DTS:X, ...), subtitles, chapters and attachments
are copied, Dolby Vision and HDR10+ metadata is carried over, and an original is only
replaced after the new file was proven to have all of it. See README.md.
"""

import argparse
import fcntl
import os
import shutil
import sys
import tempfile
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from shrink.encode import ENCODERS
from shrink.job import TEMP_SUFFIX, Settings, analyze, check, process
from shrink.quality import Limits
from shrink.remux import source_rpu
from shrink.source import CONTAINERS, Skip, Source
from shrink.state import Entry, State
from shrink.tools import ToolError
from shrink.verify import Mismatch

_print_lock = threading.Lock()


def say(message: str) -> None:
    with _print_lock:
        print(message, flush=True)


def find(paths: list[Path]) -> list[Path]:
    out: list[Path] = []
    for path in paths:
        if path.is_file():
            out.append(path.resolve())
            continue
        if not path.is_dir():
            raise SystemExit(f"{path} does not exist")
        for root, dirs, files in os.walk(path.resolve()):
            dirs[:] = [d for d in dirs if not d.startswith(".")]
            out += [Path(root, f) for f in files if Path(f).suffix.lower() in CONTAINERS]
    return sorted(set(out))


def candidates(
    paths: list[Path], settings: Settings, state: State | None, min_age: float
) -> tuple[list[Source], dict[str, list[Path]]]:
    """The files worth trying, most promising first, and the others by reason."""
    skipped: dict[str, list[Path]] = {}
    newest = time.time() - min_age * 86400

    def look(path: Path) -> tuple[Path, Source | str]:
        try:
            stat = path.stat()
            if max(stat.st_mtime, stat.st_ctime) > newest:
                return path, "too new"
            known = state.known(path, stat.st_size, stat.st_mtime_ns) if state else None
            if known and known.result != "failed":
                return path, f"known: {known.result}"
            return path, check(path, settings)
        except (Skip, ToolError, OSError) as e:
            return path, str(e)

    good: list[Source] = []
    with ThreadPoolExecutor(16) as pool:
        for path, result in pool.map(look, find(paths)):
            if isinstance(result, str):
                skipped.setdefault(result.split(":")[0], []).append(path)
            else:
                good.append(result)
    # Encoding takes time by the pixel, so bits per pixel is what an hour of it saves
    good.sort(key=lambda s: s.bits_per_pixel, reverse=True)
    return good, skipped


def cmd_scan(args: argparse.Namespace, settings: Settings) -> int:
    good, skipped = candidates(args.paths, settings, None, args.min_age_days)
    for src in good:
        say(
            f"{src.size / 1e9:8.2f} GB {src.bits_per_pixel:.3f} bpp "
            f"{src.video['codec_name']:5} {src.width}x{src.height} {src.path}"
        )
    say(f"\nto try: {len(good)} files, {sum(s.size for s in good) / 1e12:.2f} TB")
    for reason, paths in sorted(skipped.items(), key=lambda kv: -len(kv[1])):
        size = sum(p.stat().st_size for p in paths)
        say(f"left alone: {len(paths):5} files, {size / 1e12:5.2f} TB  {reason}")
    return 0


def cmd_analyze(args: argparse.Namespace, settings: Settings) -> int:
    good, skipped = candidates(args.paths, settings, None, args.min_age_days)
    for reason, paths in skipped.items():
        for path in paths:
            say(f"{path}\n  left alone: {reason}")
    settings.work.mkdir(parents=True, exist_ok=True)
    for src in good:
        say(str(src.path))
        try:
            with tempfile.TemporaryDirectory(prefix="job-", dir=settings.work) as tmp:
                source_rpu(src, Path(tmp))
                choice = analyze(src, settings, Path(tmp), say)
            say(f"  -> {settings.encoder.name} {choice.quality}, video to {choice.ratio:.0%}")
        except (Skip, ToolError, OSError, ValueError) as e:
            say(f"  left alone: {e}")
    return 0


def cmd_run(args: argparse.Namespace, settings: Settings) -> int:
    args.state.mkdir(parents=True, exist_ok=True)
    lock = (args.state / "lock").open("w")
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        raise SystemExit("mediashrink is already running") from None
    # We have the lock, so whatever is left there is from a run that was killed
    shutil.rmtree(settings.work, ignore_errors=True)
    if settings.output is None:
        for path in args.paths:
            root = path if path.is_dir() else path.parent
            for stale in root.rglob(f"*{TEMP_SUFFIX}"):
                stale.unlink()

    # A test into --output must not mark the originals as done
    state = State(args.state / "state.sqlite") if settings.output is None else None
    good, _ = candidates(args.paths, settings, state, args.min_age_days)
    say(f"{len(good)} files to try, {sum(s.size for s in good) / 1e12:.2f} TB")
    failures = 0

    def one(numbered: tuple[int, Source]) -> tuple[str, int]:
        number, src = numbered
        name = src.path.name
        say(f"[{number}/{len(good)}] {src.path}")
        size, saved = src.size, 0
        try:
            done = process(src.path, settings, lambda m: say(f"{name}:{m}"))
            result, detail = "done", str(done)
            size, saved = done.new_size, done.old_size - done.new_size
        except Skip as e:
            result, detail = "skipped", str(e)
        except (Mismatch, ToolError, OSError, ValueError) as e:
            result, detail = "failed", f"{type(e).__name__}: {e}"
        say(f"{name}: {result}: {detail}")
        if state is not None:
            state.record(Entry(str(src.path), size, src.mtime_ns, result, detail, saved))
        return result, saved

    total = 0
    with ThreadPoolExecutor(args.jobs) as pool:
        for result, saved in pool.map(one, enumerate(good, 1)):
            total += saved
            failures += result == "failed"
    say(f"saved {total / 1e9:.1f} GB, {failures} failed")
    return 1 if failures else 0


def cmd_status(args: argparse.Namespace, _: Settings) -> int:
    path = args.state / "state.sqlite"
    if not path.exists():
        raise SystemExit("nothing done yet")
    results: dict[str, list[Entry]] = {}
    for entry in State(path).entries():
        results.setdefault(entry.result, []).append(entry)
    for result, entries in sorted(results.items()):
        saved = sum(e.saved for e in entries)
        say(f"{result}: {len(entries)} files" + (f", {saved / 1e12:.2f} TB saved" if saved else ""))
    for entry in results.get("failed", []):
        say(f"  {entry.path}: {entry.detail}")
    return 0


def main() -> int:
    limits = Limits()
    cpus = os.cpu_count() or 8
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--state", type=Path, default=Path("/var/lib/mediashrink"))
    parser.add_argument(
        "--work", type=Path, help="scratch space for whole films (default: STATE/work)"
    )
    sub = parser.add_subparsers(required=True)

    files = argparse.ArgumentParser(add_help=False)
    files.add_argument("paths", type=Path, nargs="+", metavar="PATH")
    files.add_argument("--min-age-days", type=float, default=30, help="leave newer files alone")
    files.add_argument("--encoder", choices=sorted(ENCODERS), default="x265")
    files.add_argument("--preset", default="slow", help="of x265")
    files.add_argument("--min-saving", type=float, default=0.2, help="fraction of the size")
    files.add_argument("--min-bpp", type=float, default=0.05, help="bits per pixel worth trying")
    files.add_argument("--max-vmaf-loss", type=float, default=limits.vmaf_loss)
    files.add_argument("--min-xpsnr", type=float, default=limits.xpsnr_luma, help="of luma, in dB")

    sub.add_parser("scan", parents=[files]).set_defaults(func=cmd_scan)
    sub.add_parser("analyze", parents=[files]).set_defaults(func=cmd_analyze)
    run = sub.add_parser("run", parents=[files])
    run.add_argument("--jobs", type=int, default=max(1, cpus // 16), help="files at once")
    where = run.add_mutually_exclusive_group(required=True)
    where.add_argument("--replace", action="store_true", help="replace the originals")
    where.add_argument("--output", type=Path, help="write here, and keep the originals")
    run.set_defaults(func=cmd_run)
    sub.add_parser("status").set_defaults(func=cmd_status)

    args = parser.parse_args()
    if args.func is cmd_status:
        args = argparse.Namespace(**{**vars(args), **vars(files.parse_args(["."]))})
    settings = Settings(
        encoder=ENCODERS[args.encoder],
        preset=args.preset,
        limits=Limits(
            vmaf_loss=args.max_vmaf_loss,
            vmaf_loss_p99=args.max_vmaf_loss * 2,
            xpsnr_luma=args.min_xpsnr,
            xpsnr_chroma=args.min_xpsnr - 2,
        ),
        min_saving=args.min_saving,
        min_bits_per_pixel=args.min_bpp,
        work=args.work or args.state / "work",
        threads=cpus,
        output=getattr(args, "output", None),
    )
    code = args.func(args, settings)
    assert isinstance(code, int)
    return code


if __name__ == "__main__":
    sys.exit(main())
