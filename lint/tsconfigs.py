#!/usr/bin/env python3
"""Checks that every tsconfig of ours keeps the strictness flags (see AGENTS.md).

Each tracked tsconfig*.json must end up, after its "extends" chain, with "strict" and
the flags of nix/files/typescript/tsconfig.base.json on, and none of the flags that
"strict" turns on turned back off. Run from anywhere; ./lint.sh runs it.
"""

import json
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

REQUIRED = (
    "strict",
    "noFallthroughCasesInSwitch",
    "noImplicitOverride",
    "noImplicitReturns",
    "noUnusedLocals",
    "noUnusedParameters",
)
# What "strict" turns on, which a config could otherwise quietly turn off again
STRICT_FAMILY = (
    "alwaysStrict",
    "noImplicitAny",
    "noImplicitThis",
    "strictBindCallApply",
    "strictBuiltinIteratorReturn",
    "strictFunctionTypes",
    "strictNullChecks",
    "strictPropertyInitialization",
    "useUnknownInCatchVariables",
)

type CompilerOptions = dict[str, object]


def strip_jsonc(text: str) -> str:
    """JSON with comments and trailing commas (what tsc accepts) to plain JSON."""
    out: list[str] = []
    i = 0
    n = len(text)
    while i < n:
        c = text[i]
        if c == '"':
            j = i + 1
            while j < n and text[j] != '"':
                j += 2 if text[j] == "\\" else 1
            out.append(text[i : j + 1])
            i = j + 1
        elif text.startswith("//", i):
            while i < n and text[i] != "\n":
                i += 1
        elif text.startswith("/*", i):
            end = text.find("*/", i + 2)
            i = n if end < 0 else end + 2
        elif c in "]}":
            # Drop a trailing comma before the closing bracket
            k = len(out) - 1
            while k >= 0 and out[k].isspace():
                k -= 1
            if k >= 0 and out[k] == ",":
                del out[k]
            out.append(c)
            i += 1
        else:
            out.append(c)
            i += 1
    return "".join(out)


def load(path: Path) -> dict[str, object]:
    data = json.loads(strip_jsonc(path.read_text()))
    if not isinstance(data, dict):
        raise TypeError(f"{path}: not a JSON object")
    return data


def options(path: Path, seen: frozenset[Path] = frozenset()) -> CompilerOptions:
    """The compilerOptions of path, with those of its "extends" chain underneath."""
    if path in seen:
        raise ValueError(f"{path}: extends loops")
    data = load(path)
    merged: CompilerOptions = {}
    extends = data.get("extends")
    bases = [extends] if isinstance(extends, str) else extends if isinstance(extends, list) else []
    for base in bases:
        if not isinstance(base, str) or not base.startswith("."):
            # Package configs (@tsconfig/…) can't be checked here: set the flags locally
            continue
        base_path = (path.parent / base).resolve()
        if base_path.suffix != ".json":
            base_path = base_path.with_suffix(".json")
        merged.update(options(base_path, seen | {path}))
    own = data.get("compilerOptions", {})
    if not isinstance(own, dict):
        raise TypeError(f"{path}: compilerOptions is not an object")
    merged.update(own)
    return merged


def problems(opts: CompilerOptions) -> list[str]:
    found = [f"{flag} is not true" for flag in REQUIRED if opts.get(flag) is not True]
    found += [f"{flag} is turned off" for flag in STRICT_FAMILY if opts.get(flag) is False]
    return found


def main() -> int:
    listed = subprocess.run(
        ["git", "ls-files", "*tsconfig*.json"],
        cwd=ROOT,
        check=True,
        capture_output=True,
        text=True,
    ).stdout.split()
    failed = False
    for name in listed:
        try:
            found = problems(options(ROOT / name))
        except (OSError, TypeError, ValueError) as e:
            found = [str(e)]
        for problem in found:
            print(f"{name}: {problem}")
            failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
