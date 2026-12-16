"""Continuously refreshing mirror of NVIDIA/Mellanox adapter-card firmware.

Scrapes the per-card "Firmware Download Center" pages under
https://network.nvidia.com/support/firmware/firmware-downloads/ and mirrors every firmware binary
it can reach, including the ARCHIVE VERSIONS tabs.

The pages themselves are plain server-rendered HTML, no JS execution needed.
Older/EOL cards list their firmware directly in a static table; current-
generation cards (ConnectX-4 and later, BlueField, current switches, ...)
instead embed an iframe onto an Azure-hosted download wizard that only
reveals links behind a version -> OPN -> PSID AJAX cascade, so discovery
drives that cascade's endpoint directly wherever such a widget is found.

Downloads are atomic, conditional (ETag / Last-Modified) and strictly
additive: once a build is mirrored it is never deleted, so archive versions
survive NVIDIA retiring them upstream. The downloader widget's published
md5/sha256 for each file is recorded and compared, but a file is kept even
when it disagrees (NVIDIA's published checksums are wrong for some builds);
such files are logged and counted. --verify re-hashes every file already on
disk against the digest recorded when it was mirrored -- catching on-disk
corruption -- and re-fetches any that no longer match.

Usage:
    uv run nvfw-mirror --root /srv/nvidia-fw --card "ConnectX-6 Dx"
    uv run nvfw-mirror --root /srv/nvidia-fw --card connectx6dx --interval 6h
    uv run nvfw-mirror --list-cards
"""

from __future__ import annotations

import argparse
import asyncio
import logging
import random
import re
import sys
from collections.abc import Sequence
from pathlib import Path

import httpx

from nvfw_mirror.constants import USER_AGENT, log
from nvfw_mirror.discovery import discover_card_pages
from nvfw_mirror.mirror import run_once


def parse_duration(spec: str) -> float:
    """Parse ``30``/``30s``/``15m``/``6h``/``2d`` into seconds."""
    if match := re.fullmatch(r"(\d+(?:\.\d+)?)\s*([smhd]?)", spec.strip().lower()):
        value, unit = float(match.group(1)), match.group(2)
        return value * {"": 1, "s": 1, "m": 60, "h": 3600, "d": 86400}[unit]
    raise argparse.ArgumentTypeError(f"invalid duration: {spec!r}")


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="nvfw-mirror",
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument(
        "--root",
        type=Path,
        default=Path("./nvidia-firmware"),
        help="archive root directory (default: ./nvidia-firmware)",
    )
    parser.add_argument(
        "--card",
        action="append",
        default=[],
        metavar="NAME",
        help="card name or slug, repeatable; omit for every card",
    )
    parser.add_argument(
        "--interval",
        type=parse_duration,
        default=None,
        metavar="DUR",
        help="refresh forever every DUR (e.g. 6h); omit to run once",
    )
    parser.add_argument(
        "--concurrency", type=int, default=4, help="parallel downloads (default: 4)"
    )
    parser.add_argument(
        "--verify",
        action="store_true",
        help="re-hash every mirrored file against the digest recorded when it was "
        "mirrored and re-fetch any that no longer match; exits non-zero if a "
        "damaged file cannot be re-fetched",
    )
    parser.add_argument(
        "--raw-dump", action="store_true", help="save fetched page HTML for debugging"
    )
    parser.add_argument(
        "--list-cards", action="store_true", help="print the discovered card catalogue and exit"
    )
    parser.add_argument(
        "--log-level", default="INFO", choices=["DEBUG", "INFO", "WARNING", "ERROR"]
    )
    return parser


async def amain(argv: Sequence[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    logging.basicConfig(
        level=args.log_level,
        format="%(asctime)s %(levelname)-7s %(message)s",
        datefmt="%H:%M:%S",
    )
    # httpx logs one "HTTP Request: ..." line per call at INFO; that detail
    # only belongs in the log when the user explicitly asks for DEBUG.
    logging.getLogger("httpx").setLevel(
        logging.DEBUG if args.log_level == "DEBUG" else logging.WARNING
    )

    if args.list_cards:
        async with httpx.AsyncClient(
            follow_redirects=True, headers={"User-Agent": USER_AGENT}
        ) as client:
            for slug, url in sorted((await discover_card_pages(client)).items()):
                print(f"{slug:<24} {url}")
        return 0

    args.root.mkdir(parents=True, exist_ok=True)

    while True:
        started = asyncio.get_running_loop().time()
        try:
            failures = await run_once(
                args.card,
                args.root,
                concurrency=args.concurrency,
                verify=args.verify,
                raw_dump=args.raw_dump,
            )
        except Exception:
            log.exception("refresh cycle failed")
            if args.interval is None:
                return 1
        else:
            if failures:
                log.error("%d mirrored file(s) damaged on disk and not re-fetchable", failures)
            if args.interval is None:
                return 1 if failures else 0

        elapsed = asyncio.get_running_loop().time() - started
        # Jitter so many mirrors don't hammer NVIDIA in lockstep.
        sleep_for = max(60.0, args.interval - elapsed) * random.uniform(0.9, 1.1)
        log.info("next refresh in %.0f min", sleep_for / 60)
        await asyncio.sleep(sleep_for)


def main() -> int:
    try:
        return asyncio.run(amain())
    except KeyboardInterrupt:
        return 130


if __name__ == "__main__":
    sys.exit(main())
