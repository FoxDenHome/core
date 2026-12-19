#!/usr/bin/env python3
"""Keep the ZIMs of a kiwix-serve data directory up to date.

Every `*.zim` in the data directory is matched to its book in the Kiwix
catalog by name and flavour (from the filename, `<name>[_<flavour>]_<date>.zim`).
When the catalog has a newer build, it is downloaded into `.partial/`
(resuming where it left off), checked against the SHA-256 of its metalink,
moved into place, and the old file is deleted.

`reindex` (re)builds the kiwix-serve library XML from the ZIMs present,
which kiwix-serve reloads by itself (`--monitorLibrary`).

Commands:
  status    show what the updater is doing (from its status file)
  check     list the ZIMs and whether a newer build exists
  update    download and install every newer build, then reindex
  reindex   rebuild the library XML if the set of ZIMs changed
"""

import argparse
import datetime
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.parse
import urllib.request
import xml.etree.ElementTree as ET
from http.client import HTTPResponse
from typing import Literal, NotRequired, TypedDict, Unpack

CATALOG = "https://library.kiwix.org/catalog/v2/entries"
USER_AGENT = "kiwix-update (FoxDen)"
NS_ATOM = "{http://www.w3.org/2005/Atom}"
NS_META4 = "{urn:ietf:params:xml:ns:metalink}"
ZIM_RE = re.compile(r"^(?P<base>.+)_(?P<date>\d{4}-\d{2})(?P<suffix>[a-z]?)\.zim$")
CHUNK = 4 * 1024 * 1024
STATUS_INTERVAL = 2.0
FREE_MARGIN = 10 * 1024**3

# A ZIM's date and its suffix (2024-01, a), which order its builds
Version = tuple[str, str]


class Candidate(TypedDict):
    filename: str
    version: Version
    meta4: str
    size: int


class PlanItem(TypedDict):
    base: str
    local: str
    older_local: list[str]
    error: NotRequired[str]
    latest: NotRequired[str]
    size: NotRequired[int]
    meta4: NotRequired[str]
    update: NotRequired[bool]


class StatusData(TypedDict, total=False):
    state: str
    pid: int
    started_at: str
    finished_at: str
    updated_at: str
    file: str
    mirror: str
    done: int
    total: int
    speed: float
    eta: float | None
    attempt: int
    position: str
    queue: list[str]
    last_error: str
    results: dict[str, str]


# What only describes the download in progress, dropped when an update run ends
ProgressKey = Literal[
    "file", "mirror", "done", "total", "speed", "eta", "attempt", "position", "queue"
]


class Args(argparse.Namespace):
    data_dir: str | None
    library: str | None
    status: str | None
    kiwix_manage: str
    command: str
    attempts: int  # update
    force: bool  # reindex


def now() -> str:
    return datetime.datetime.now(datetime.UTC).isoformat(timespec="seconds")


def fmt_bytes(n: float) -> str:
    for unit in ("B", "KiB", "MiB", "GiB", "TiB"):
        if abs(n) < 1024 or unit == "TiB":
            return f"{n:.1f} {unit}" if unit != "B" else f"{int(n)} B"
        n /= 1024
    return str(n)


def fmt_duration(s: float) -> str:
    s = int(s)
    h, rem = divmod(s, 3600)
    m, s = divmod(rem, 60)
    return f"{h}h{m:02d}m" if h else f"{m}m{s:02d}s"


def parse_zim_name(filename: str) -> tuple[str, Version] | None:
    m = ZIM_RE.match(filename)
    if not m:
        return None
    return m.group("base"), (m.group("date"), m.group("suffix"))


def http_get(
    url: str, timeout: float = 60, headers: dict[str, str] | None = None
) -> HTTPResponse:
    req = urllib.request.Request(
        url, headers={"User-Agent": USER_AGENT, **(headers or {})}
    )
    # What urlopen returns for http(s) URLs (typeshed has it as Any)
    resp: HTTPResponse = urllib.request.urlopen(req, timeout=timeout)
    return resp


class Status:
    """The JSON status file `kiwix-update status` reads."""

    def __init__(self, path: str | None) -> None:
        self.path = path
        self.data: StatusData = {}
        self._last_write = 0.0
        if path:
            try:
                with open(path) as f:
                    self.data = json.load(f)
            except (OSError, ValueError):
                self.data = {}

    def set(self, force: bool = True, **kwargs: Unpack[StatusData]) -> None:
        self.data.update(kwargs)
        self.data["updated_at"] = now()
        self.data["pid"] = os.getpid()
        if not self.path:
            return
        t = time.monotonic()
        if not force and t - self._last_write < STATUS_INTERVAL:
            return
        self._last_write = t
        d = os.path.dirname(self.path)
        fd, tmp = tempfile.mkstemp(dir=d, prefix=".status.")
        with os.fdopen(fd, "w") as f:
            json.dump(self.data, f, indent=2)
        os.chmod(tmp, 0o644)
        os.replace(tmp, self.path)


def catalog_latest(base: str) -> Candidate | None:
    """Newest catalog build for a local ZIM's base name (name, or name_flavour)."""
    candidates: list[tuple[str, str | None]] = [(base, None)]
    flavour: str | None
    if "_" in base:
        name, flavour = base.rsplit("_", 1)
        candidates.append((name, flavour))
    for name, flavour in candidates:
        url = f"{CATALOG}?{urllib.parse.urlencode({'name': name, 'count': '-1'})}"
        with http_get(url) as r:
            root = ET.fromstring(r.read())
        best: Candidate | None = None
        for entry in root.iter(f"{NS_ATOM}entry"):
            if (entry.findtext(f"{NS_ATOM}name") or "") != name:
                continue
            if (entry.findtext(f"{NS_ATOM}flavour") or None) != flavour:
                continue
            for link in entry.iter(f"{NS_ATOM}link"):
                href = link.get("href", "")
                if link.get("type") != "application/x-zim" or not href.endswith(
                    ".zim.meta4"
                ):
                    continue
                filename = href.rsplit("/", 1)[1].removesuffix(".meta4")
                parsed = parse_zim_name(filename)
                if not parsed or parsed[0] != base:
                    continue
                cand: Candidate = {
                    "filename": filename,
                    "version": parsed[1],
                    "meta4": href,
                    "size": int(link.get("length") or 0),
                }
                if best is None or cand["version"] > best["version"]:
                    best = cand
        if best:
            return best
    return None


def scan(data_dir: str) -> dict[str, list[tuple[Version, str]]]:
    """Local ZIMs, grouped by base name; only the newest of each base counts."""
    books: dict[str, list[tuple[Version, str]]] = {}
    for filename in sorted(os.listdir(data_dir)):
        parsed = parse_zim_name(filename)
        if not parsed or not os.path.isfile(os.path.join(data_dir, filename)):
            continue
        base, version = parsed
        books.setdefault(base, []).append((version, filename))
    return {base: sorted(files) for base, files in books.items()}


def plan(data_dir: str) -> list[PlanItem]:
    result: list[PlanItem] = []
    for base, files in scan(data_dir).items():
        version, filename = files[-1]
        item: PlanItem = {
            "base": base,
            "local": filename,
            "older_local": [f for _, f in files[:-1]],
        }
        try:
            latest = catalog_latest(base)
        except Exception as e:  # noqa: BLE001
            item["error"] = f"catalog lookup failed: {e}"
            result.append(item)
            continue
        if latest is None:
            item["error"] = "not found in the Kiwix catalog"
        else:
            item["latest"] = latest["filename"]
            item["size"] = latest["size"]
            item["meta4"] = latest["meta4"]
            item["update"] = latest["version"] > version
        result.append(item)
    return result


def read_meta4(url: str) -> tuple[int, str | None, list[str]]:
    with http_get(url) as r:
        root = ET.fromstring(r.read())
    f = root.find(f"{NS_META4}file")
    if f is None:
        raise RuntimeError(f"no <file> in {url}")
    size = int(f.findtext(f"{NS_META4}size") or 0)
    sha256 = None
    for h in f.iter(f"{NS_META4}hash"):
        if h.get("type") == "sha-256":
            sha256 = (h.text or "").strip().lower()
    urls = sorted(
        (
            (int(u.get("priority") or 999), (u.text or "").strip())
            for u in f.iter(f"{NS_META4}url")
        ),
        key=lambda x: x[0],
    )
    mirrors = [u for _, u in urls if u]
    mirrors.append(url.removesuffix(".meta4"))
    return size, sha256, mirrors


def download(item: PlanItem, data_dir: str, status: Status, attempts: int) -> None:
    size, sha256, mirrors = read_meta4(item["meta4"])
    if not sha256:
        raise RuntimeError("metalink has no SHA-256")
    partial_dir = os.path.join(data_dir, ".partial")
    os.makedirs(partial_dir, exist_ok=True)
    partial = os.path.join(partial_dir, item["latest"])
    for stale in os.listdir(partial_dir):
        if (
            stale != item["latest"]
            and (parsed := parse_zim_name(stale))
            and parsed[0] == item["base"]
        ):
            os.unlink(os.path.join(partial_dir, stale))

    have = os.path.getsize(partial) if os.path.exists(partial) else 0
    if have > size:
        os.unlink(partial)
        have = 0
    needed = size - have + FREE_MARGIN
    free = shutil.disk_usage(data_dir).free
    if free < needed:
        raise RuntimeError(
            f"not enough space: need {fmt_bytes(needed)}, {fmt_bytes(free)} free"
        )

    hasher = hashlib.sha256()
    if have:
        status.set(
            state="hashing partial download", file=item["latest"], done=0, total=have
        )
        with open(partial, "rb") as f:
            done = 0
            while chunk := f.read(CHUNK):
                hasher.update(chunk)
                done += len(chunk)
                status.set(force=False, done=done)

    started = time.monotonic()
    started_bytes = have
    tries = 0
    while have < size:
        mirror = mirrors[tries % len(mirrors)]
        tries += 1
        status.set(
            state="downloading",
            file=item["latest"],
            mirror=mirror,
            done=have,
            total=size,
            attempt=tries,
        )
        try:
            headers = {"Range": f"bytes={have}-"} if have else {}
            with http_get(mirror, timeout=120, headers=headers) as r:
                if have and r.status != 206:
                    raise RuntimeError(
                        f"{mirror} ignored the range request (HTTP {r.status})"
                    )
                with open(partial, "ab") as out:
                    while chunk := r.read(CHUNK):
                        out.write(chunk)
                        hasher.update(chunk)
                        have += len(chunk)
                        elapsed = time.monotonic() - started
                        speed = (have - started_bytes) / elapsed if elapsed > 0 else 0
                        status.set(
                            force=False,
                            done=have,
                            speed=speed,
                            eta=(size - have) / speed if speed > 0 else None,
                        )
                        if have > size:
                            raise RuntimeError(
                                "download is larger than the metalink says"
                            )
        except Exception as e:
            print(f"{item['latest']}: {mirror}: {e}", file=sys.stderr, flush=True)
            if have > size:
                os.unlink(partial)
                raise
            if tries >= attempts:
                raise RuntimeError(f"giving up after {tries} attempts: {e}") from e
            status.set(state="retrying", last_error=str(e))
            time.sleep(min(300, 10 * tries))
            continue

    status.set(state="verifying", done=have, total=size)
    if hasher.hexdigest() != sha256:
        os.unlink(partial)
        raise RuntimeError("SHA-256 mismatch, discarded the download")
    os.chmod(partial, 0o644)
    final = os.path.join(data_dir, item["latest"])
    os.replace(partial, final)
    print(f"installed {item['latest']} ({fmt_bytes(size)})", flush=True)
    for old in [item["local"], *item["older_local"]]:
        try:
            os.unlink(os.path.join(data_dir, old))
            print(f"removed {old}", flush=True)
        except FileNotFoundError:
            pass


def reindex(
    data_dir: str, library: str, kiwix_manage: str, force: bool = False
) -> bool:
    zims = sorted(
        f
        for f in os.listdir(data_dir)
        if f.endswith(".zim") and os.path.isfile(os.path.join(data_dir, f))
    )
    fingerprint = json.dumps(
        [
            [
                f,
                os.stat(os.path.join(data_dir, f)).st_size,
                os.stat(os.path.join(data_dir, f)).st_mtime_ns,
            ]
            for f in zims
        ]
    )
    fp_path = library + ".fingerprint"
    if not force and os.path.exists(library):
        try:
            with open(fp_path) as f:
                if f.read() == fingerprint:
                    return False
        except OSError:
            pass
    d = os.path.dirname(library)
    fd, tmp = tempfile.mkstemp(dir=d, prefix=".library.", suffix=".xml")
    os.close(fd)
    os.unlink(tmp)
    try:
        if zims:
            subprocess.run(
                [kiwix_manage, tmp, "add", *(os.path.join(data_dir, f) for f in zims)],
                check=True,
                stdout=subprocess.DEVNULL,
            )
        else:
            with open(tmp, "w") as f:
                f.write('<library version="20110515"></library>\n')
        os.chmod(tmp, 0o644)
        os.replace(tmp, library)
    finally:
        if os.path.exists(tmp):
            os.unlink(tmp)
    with open(fp_path, "w") as f:
        f.write(fingerprint)
    print(f"library rebuilt with {len(zims)} ZIM(s)", flush=True)
    return True


def cmd_check(args: Args, data_dir: str) -> int:
    for item in plan(data_dir):
        if "error" in item:
            print(f"{item['local']}: {item['error']}")
        elif item["update"]:
            print(f"{item['local']} -> {item['latest']} ({fmt_bytes(item['size'])})")
        else:
            print(f"{item['local']}: up to date")
        for old in item["older_local"]:
            print(f"  older copy to remove: {old}")
    return 0


def cmd_update(args: Args, data_dir: str) -> int:
    status = Status(args.status)
    status.data = {"state": "checking", "started_at": now(), "results": {}}
    status.set()
    failed = False
    try:
        items = plan(data_dir)
        todo = [i for i in items if i.get("update")]
        status.set(queue=[i["latest"] for i in todo])
        for item in items:
            if "error" in item:
                status.data["results"][item["local"]] = f"error: {item['error']}"
                failed = True
            elif not item["update"]:
                status.data["results"][item["local"]] = "up to date"
        for n, item in enumerate(todo, 1):
            status.set(
                position=f"{n}/{len(todo)}", queue=[i["latest"] for i in todo[n:]]
            )
            print(f"updating {item['local']} -> {item['latest']}", flush=True)
            try:
                download(item, data_dir, status, args.attempts)
                status.data["results"][item["local"]] = f"updated to {item['latest']}"
            except Exception as e:  # noqa: BLE001
                print(f"{item['latest']}: {e}", file=sys.stderr, flush=True)
                status.data["results"][item["local"]] = f"error: {e}"
                failed = True
            if args.library:
                reindex(data_dir, args.library, args.kiwix_manage)
        if args.library:
            reindex(data_dir, args.library, args.kiwix_manage)
    except Exception as e:
        status.set(state="failed", last_error=str(e), finished_at=now())
        raise
    progress_keys: tuple[ProgressKey, ...] = (
        "file",
        "mirror",
        "done",
        "total",
        "speed",
        "eta",
        "attempt",
        "position",
        "queue",
    )
    for k in progress_keys:
        status.data.pop(k, None)
    status.set(state="failed" if failed else "idle", finished_at=now())
    return 1 if failed else 0


def cmd_reindex(args: Args, data_dir: str, library: str) -> int:
    reindex(data_dir, library, args.kiwix_manage, force=args.force)
    return 0


def cmd_status(args: Args) -> int:
    s = Status(args.status).data
    if not s:
        print("no status yet (the updater has not run since boot)")
        return 0
    state = s.get("state", "?")
    running = False
    if s.get("pid") and state not in ("idle", "failed"):
        running = os.path.exists(f"/proc/{s['pid']}")
        if not running:
            state += " (updater no longer running)"
    print(f"state:     {state}")
    if s.get("started_at"):
        print(f"started:   {s['started_at']}")
    if s.get("finished_at") and not running:
        print(f"finished:  {s['finished_at']}")
    if s.get("file"):
        print(
            f"file:      {s['file']}"
            + (f"  [{s['position']}]" if s.get("position") else "")
        )
    if s.get("total"):
        done, total = s.get("done", 0), s["total"]
        pct = 100 * done / total
        bar_w = 40
        filled = int(bar_w * done / total)
        line = f"progress:  [{'#' * filled}{'.' * (bar_w - filled)}] {pct:5.1f}%  {fmt_bytes(done)} / {fmt_bytes(total)}"
        if s.get("speed") and state == "downloading":
            line += f"  {fmt_bytes(s['speed'])}/s"
            if (eta := s.get("eta")) is not None:
                line += f"  ETA {fmt_duration(eta)}"
        print(line)
    if s.get("mirror") and state in ("downloading", "retrying"):
        print(f"mirror:    {s['mirror']}")
    if s.get("queue"):
        print(f"queued:    {', '.join(s['queue'])}")
    if s.get("last_error"):
        print(f"last error: {s['last_error']}")
    if s.get("results"):
        print("results:")
        for k, v in sorted(s["results"].items()):
            print(f"  {k}: {v}")
    print(f"as of:     {s.get('updated_at', '?')}")
    return 0


def main() -> int:
    p = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    p.add_argument("--data-dir", default=os.environ.get("KIWIX_DATA_DIR"))
    p.add_argument("--library", default=os.environ.get("KIWIX_LIBRARY"))
    p.add_argument("--status", default=os.environ.get("KIWIX_UPDATE_STATUS"))
    p.add_argument(
        "--kiwix-manage", default=os.environ.get("KIWIX_MANAGE", "kiwix-manage")
    )
    sub = p.add_subparsers(dest="command", required=True)
    sub.add_parser("status")
    sub.add_parser("check")
    u = sub.add_parser("update")
    u.add_argument(
        "--attempts", type=int, default=20, help="download attempts per file"
    )
    r = sub.add_parser("reindex")
    r.add_argument("--force", action="store_true")
    args = p.parse_args(namespace=Args())

    if args.command == "status":
        if not args.status:
            p.error("--status (or KIWIX_UPDATE_STATUS) is required")
        return cmd_status(args)
    if not args.data_dir:
        p.error("--data-dir (or KIWIX_DATA_DIR) is required")
    if args.command == "reindex":
        if not args.library:
            p.error("--library (or KIWIX_LIBRARY) is required")
        return cmd_reindex(args, args.data_dir, args.library)
    return {"check": cmd_check, "update": cmd_update}[args.command](args, args.data_dir)


if __name__ == "__main__":
    sys.exit(main())
