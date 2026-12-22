"""Running the external tools (ffmpeg, mkvmerge, dovi_tool, hdr10plus_tool)."""

import json
import subprocess
from collections.abc import Iterator, Sequence
from pathlib import Path
from typing import Any


class ToolError(Exception):
    """A tool failed; the message has the end of its stderr."""


type Arg = str | Path


def _fail(cmd: Sequence[Arg], code: int, stderr: str) -> ToolError:
    return ToolError(f"{cmd[0]} exited with {code}: {stderr.strip()[-1500:]}")


def run(cmd: Sequence[Arg], *, ok: tuple[int, ...] = (0,)) -> str:
    """Runs cmd and returns its stdout."""
    p = subprocess.run(
        cmd,
        check=False,
        stdin=subprocess.DEVNULL,
        capture_output=True,
        text=True,
        errors="replace",
    )
    if p.returncode not in ok:
        # mkvmerge reports errors on stdout
        raise _fail(cmd, p.returncode, p.stderr or p.stdout)
    return p.stdout


def run_json(cmd: Sequence[Arg]) -> dict[str, Any]:
    data = json.loads(run(cmd))
    if not isinstance(data, dict):
        raise ToolError(f"{cmd[0]}: expected a JSON object")
    return data


def lines(cmd: Sequence[Arg]) -> Iterator[str]:
    """Yields cmd's stdout line by line, for output too long to hold."""
    with subprocess.Popen(
        cmd,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        # Not a pipe: nobody drains it while we read stdout
        stderr=subprocess.DEVNULL,
        text=True,
        errors="replace",
    ) as p:
        assert p.stdout is not None
        for line in p.stdout:
            yield line.rstrip("\n")
    if p.returncode != 0:
        raise _fail(cmd, p.returncode, "")


def pipe(producer: Sequence[Arg], consumer: Sequence[Arg]) -> str:
    """Runs producer | consumer and returns the consumer's output (both streams)."""
    with subprocess.Popen(
        producer,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
    ) as src:
        out = subprocess.run(
            consumer,
            check=False,
            stdin=src.stdout,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            errors="replace",
        )
        if src.stdout is not None:
            src.stdout.close()
    if out.returncode != 0:
        raise _fail(consumer, out.returncode, out.stdout)
    if src.returncode != 0:
        raise _fail(producer, src.returncode, "")
    return out.stdout


FFMPEG: tuple[str, ...] = ("ffmpeg", "-nostdin", "-hide_banner", "-v", "error", "-y")
FFPROBE: tuple[str, ...] = ("ffprobe", "-v", "error")
# Decode without the container's crop: the crop is carried over as metadata
# instead, so the encoded picture stays the source's
DECODE: tuple[str, ...] = ("-apply_cropping", "codec")
