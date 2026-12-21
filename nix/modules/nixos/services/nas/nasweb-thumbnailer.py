# Renders and caches thumbnails for nasweb's grid view.
#
# nginx (foxindex) has already checked access (login or share token) and maps
# "?thumb=<size>" to an internal "/_jsindex-static/_thumb/<size>/<fs path>"
# location proxied here. Results are cached on disk keyed by path, mtime and
# size, so a changed file gets a fresh thumbnail and nothing is rendered twice.
#
# ROMs (foxindex adds "?boxart=<system>") get box art instead: the matching
# Named_Boxarts image of libretro-thumbnails (No-Intro names, like the ROMs),
# fetched from GitHub the first time it's asked for and cached like the rest.
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from dataclasses import dataclass
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, quote, unquote, urlparse

ROOT = os.path.realpath(os.environ.get("THUMB_ROOT", "/data"))
CACHE = os.environ["CACHE_DIRECTORY"].split(":")[0]
VIPSTHUMBNAIL = os.environ["VIPSTHUMBNAIL"]
FFMPEG = os.environ["FFMPEG"]
GIT = os.environ.get("GIT", "git")
LISTEN_HOST, LISTEN_PORT = os.environ.get("LISTEN", "127.0.0.1:4190").rsplit(":", 1)
WORKERS = int(os.environ.get("WORKERS", "4"))
# Drop cache entries nobody asked for in this long (their source is usually gone or changed)
PRUNE_AFTER = int(os.environ.get("PRUNE_AFTER_DAYS", "90")) * 86400
# Refresh an entry's mtime at most this often when it gets served, as the "last used" marker
TOUCH_AFTER = 86400

PREFIX = "/_jsindex-static/_thumb/"
SIZES = {
    "small": (400, 75),
    "large": (1920, 85),
}
IMAGE_EXTS = {
    "jpg", "jpeg", "png", "gif", "webp", "avif", "bmp", "svg", "ico",
    "apng", "jxl", "heic", "heif", "tif", "tiff",
}
VIDEO_EXTS = {"mp4", "webm", "m4v", "mov", "ogv", "mkv"}

# foxindex system id (foxindex-core's roms.rs) -> libretro-thumbnails repos, best first
BOXART_REPOS = {
    "nes": ["Nintendo - Nintendo Entertainment System"],
    "fds": ["Nintendo - Family Computer Disk System"],
    "snes": ["Nintendo - Super Nintendo Entertainment System"],
    "megadrive": ["Sega - Mega Drive - Genesis"],
    "megacd": ["Sega - Mega-CD - Sega CD"],
    "mastersystem": ["Sega - Master System - Mark III"],
    "gamegear": ["Sega - Game Gear"],
    "sg1000": ["Sega - SG-1000"],
    "32x": ["Sega - 32X"],
    "gb": ["Nintendo - Game Boy"],
    "gbc": ["Nintendo - Game Boy Color"],
    "gba": ["Nintendo - Game Boy Advance"],
    "pce": ["NEC - PC Engine - TurboGrafx 16"],
    "pcecd": ["NEC - PC Engine CD - TurboGrafx-CD"],
    "ngp": ["SNK - Neo Geo Pocket Color", "SNK - Neo Geo Pocket"],
    "wswan": ["Bandai - WonderSwan Color", "Bandai - WonderSwan"],
    "lynx": ["Atari - Lynx"],
    "coleco": ["Coleco - ColecoVision"],
    "vectrex": ["GCE - Vectrex"],
    "virtualboy": ["Nintendo - Virtual Boy"],
    "atari2600": ["Atari - 2600"],
    "atari7800": ["Atari - 7800"],
    "amiga": ["Commodore - Amiga"],
}
# Which disk of a game on several ("(Disk 1 of 2)", "_Disk1"): box art is per game
BOXART_DISK = re.compile(r"\s*\(\s*disk\s*\d+(?:\s*of\s*\d+)?[^)]*\)|[\s_-]disk[\s_-]*\d+", re.IGNORECASE)
BOXART_RAW = "https://raw.githubusercontent.com/libretro-thumbnails"
# How long a fetched list of box art names, or "no box art for this ROM", is trusted
BOXART_INDEX_TTL = 7 * 86400
BOXART_MISS_TTL = 7 * 86400
# After the index fetch failed, don't retry for this long
BOXART_INDEX_RETRY = 3600
# After GitHub didn't answer, fetch nothing from it for this long (cached box art is still served)
BOXART_DOWN_FOR = 600
# Preferred regions when a game has several boxes and the ROM's own tags don't decide
BOXART_REGIONS = ["USA", "World", "Europe", "Japan"]

# Named_Boxarts names (without .png) by title (the part before " (")
BoxartIndex = dict[str, list[str]]


@dataclass
class KeyLock:
    """One render (or box art fetch) of a cache key at a time; dropped when nobody holds it"""
    lock: threading.Lock
    users: int


render_slots = threading.BoundedSemaphore(WORKERS)
key_locks: dict[str, KeyLock] = {}
key_locks_lock = threading.Lock()


def log(msg: str) -> None:
    print(msg, file=sys.stderr, flush=True)


def run(cmd: list[str], timeout: float) -> None:
    res = subprocess.run(
        cmd,
        check=False,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.PIPE,
        timeout=timeout,
    )
    if res.returncode != 0:
        raise RuntimeError(f"{cmd[0]} exited {res.returncode}: {res.stderr.decode(errors='replace').strip()[-500:]}")


def vips_thumbnail(src: str, dst: str, size: str) -> None:
    dim, quality = SIZES[size]
    run([
        VIPSTHUMBNAIL, src,
        "--size", f"{dim}x{dim}>",
        "-o", f"{dst}[Q={quality},strip]",
    ], timeout=120)


def video_frame(src: str, dst: str) -> None:
    # Seek a bit in to skip black intro frames, but tiny clips may be shorter than that
    for seek in ("1", "0"):
        try:
            run([
                FFMPEG, "-nostdin", "-v", "error", "-y",
                "-ss", seek, "-i", src,
                "-frames:v", "1", "-f", "image2", "-c:v", "png", dst,
            ], timeout=60)
        except RuntimeError:
            if seek == "0":
                raise
            continue
        # Seeking past the end of a short clip "succeeds" without writing anything
        if os.path.exists(dst) and os.path.getsize(dst) > 0:
            return
    raise RuntimeError("ffmpeg produced no frame")


def render(src: str, kind: str, size: str, out: str) -> None:
    with tempfile.TemporaryDirectory(dir=CACHE, prefix=".work-") as work:
        dst = os.path.join(work, "thumb.webp")
        if kind == "video":
            frame = os.path.join(work, "frame.png")
            video_frame(src, frame)
            vips_thumbnail(frame, dst, size)
        else:
            try:
                vips_thumbnail(src, dst, size)
            except RuntimeError:
                # e.g. formats libvips has no loader for, ffmpeg might
                frame = os.path.join(work, "frame.png")
                video_frame(src, frame)
                vips_thumbnail(frame, dst, size)
        os.replace(dst, out)


def http_get(url: str, timeout: float = 10) -> bytes:
    req = urllib.request.Request(url, headers={"User-Agent": "nasweb-thumbnailer"})
    with urllib.request.urlopen(req, timeout=timeout) as res:
        data: bytes = res.read()
        return data


def boxart_repo_slug(repo: str) -> str:
    return repo.replace(" ", "_")


# repo -> (checked at, {title: [names]} or None). Entries count as fresh for
# BOXART_INDEX_TTL with an index, for BOXART_INDEX_RETRY without one.
boxart_indexes: dict[str, tuple[float, BoxartIndex | None]] = {}
boxart_indexes_lock = threading.Lock()
# One fetch per repo at a time; other repos (and cached ones) don't wait for it
boxart_fetch_locks = {repo: threading.Lock() for repos in BOXART_REPOS.values() for repo in repos}
boxart_down_until = 0.0


def boxart_github_down() -> None:
    global boxart_down_until
    boxart_down_until = time.time() + BOXART_DOWN_FOR


def boxart_index_cached(repo: str, now: float) -> tuple[bool, BoxartIndex | None]:
    """(True, index or None) if the in-memory entry is fresh, else (False, the stale index or None)"""
    with boxart_indexes_lock:
        cached = boxart_indexes.get(repo)
    if not cached:
        return False, None
    at, index = cached
    fresh_for = BOXART_INDEX_TTL if index is not None else BOXART_INDEX_RETRY
    return now - at < fresh_for, index


def boxart_index_store(repo: str, at: float, index: BoxartIndex | None) -> None:
    with boxart_indexes_lock:
        boxart_indexes[repo] = (at, index)


def boxart_index_fetch(repo: str) -> BoxartIndex:
    """Names (without .png) in the repo's Named_Boxarts, grouped by title (the part before " (")

    A shallow, blob-less git fetch: only the trees (a few hundred KB), and no
    GitHub API rate limit.
    """
    url = f"https://github.com/libretro-thumbnails/{boxart_repo_slug(repo)}.git"
    with tempfile.TemporaryDirectory(dir=CACHE, prefix=".work-") as work:
        env = {**os.environ, "HOME": work, "GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0"}

        def git(*args: str) -> bytes:
            return subprocess.run(
                [GIT, "-C", work, *args], check=True, env=env, timeout=30,
                stdin=subprocess.DEVNULL, capture_output=True,
            ).stdout

        git("init", "-q")
        git("fetch", "-q", "--depth", "1", "--filter=blob:none", url, "master")
        listing = git("ls-tree", "-z", "--name-only", "FETCH_HEAD", "Named_Boxarts/")
    by_title: BoxartIndex = {}
    for entry in listing.decode().split("\0"):
        if entry.endswith(".png"):
            name = entry[len("Named_Boxarts/"):-4]
            by_title.setdefault(name.split(" (", 1)[0], []).append(name)
    return by_title


def boxart_index(repo: str) -> BoxartIndex | None:
    """The repo's index from memory, disk or GitHub; None if unavailable right now"""
    now = time.time()
    fresh, index = boxart_index_cached(repo, now)
    if fresh:
        return index
    with boxart_fetch_locks[repo]:
        # Someone else may have refreshed it while we waited
        fresh, stale = boxart_index_cached(repo, now)
        if fresh:
            return stale
        path = os.path.join(CACHE, "boxart-index", f"{boxart_repo_slug(repo)}.json")
        try:
            disk_at = os.stat(path).st_mtime
            with open(path) as f:
                # Written by boxart_index_fetch's caller below
                disk: BoxartIndex = json.load(f)
            if now - disk_at < BOXART_INDEX_TTL:
                boxart_index_store(repo, disk_at, disk)
                return disk
            stale = stale or disk
        except (FileNotFoundError, ValueError):
            pass

        if now >= boxart_down_until:
            try:
                index = boxart_index_fetch(repo)
            except Exception as e:  # noqa: BLE001
                log(f"fetching the box art index of {repo} failed: {e}")
                boxart_github_down()
            else:
                os.makedirs(os.path.dirname(path), exist_ok=True)
                with tempfile.NamedTemporaryFile("w", dir=os.path.dirname(path), delete=False) as tmp:
                    json.dump(index, tmp)
                os.replace(tmp.name, path)
                boxart_index_store(repo, now, index)
                return index

        # No fresh index: an old one beats none, retried after BOXART_INDEX_RETRY either way
        if stale is not None:
            boxart_index_store(repo, now - BOXART_INDEX_TTL + BOXART_INDEX_RETRY, stale)
        else:
            boxart_index_store(repo, now, None)
        return stale


def boxart_name(rom_name: str) -> str:
    """libretro-thumbnails' file name for a game name: these characters become _"""
    return re.sub(r'[&*/:`<>?\\|"]', "_", rom_name)


def boxart_match(index: BoxartIndex, rom_base: str) -> str | None:
    """Best Named_Boxarts name for a ROM file name without extension, or None"""
    want = boxart_name(rom_base)
    title = want.split(" (", 1)[0]
    names = index.get(title)
    if not names:
        return None
    if want in names:
        return want
    tags = set(re.findall(r"\(([^)]*)\)", want))
    regions = {r.strip() for t in tags for r in t.split(",")}

    def score(name: str) -> tuple[int, int, int]:
        their = set(re.findall(r"\(([^)]*)\)", name))
        their_regions = {r.strip() for t in their for r in t.split(",")}
        pref = min((BOXART_REGIONS.index(r) for r in their_regions if r in BOXART_REGIONS), default=len(BOXART_REGIONS))
        return (len(tags & their) * 2 + len(regions & their_regions), -pref, -len(name))

    return max(names, key=score)


def get_boxart(system: str, rom_path: str, size: str) -> tuple[str, str] | None:
    """Returns (path, etag), or None if there's no box art for this ROM"""
    rom_base = BOXART_DISK.sub("", os.path.basename(rom_path).rsplit(".", 1)[0]).strip()
    miss_key = hashlib.sha256(f"boxart-miss\0{system}\0{rom_base}".encode()).hexdigest()
    miss = os.path.join(CACHE, miss_key[:2], f"{miss_key}.nobox")
    try:
        if time.time() - os.stat(miss).st_mtime < BOXART_MISS_TTL:
            return None
    except FileNotFoundError:
        pass

    unavailable = False
    for repo in BOXART_REPOS[system]:
        index = boxart_index(repo)
        name: str | None
        if index is None:
            # No index right now (GitHub unreachable?): the exact name may still be there
            unavailable = True
            name = boxart_name(rom_base)
        else:
            name = boxart_match(index, rom_base)
            if name is None:
                continue
        key = hashlib.sha256(f"boxart\0{repo}\0{name}\0{size}".encode()).hexdigest()
        shard = os.path.join(CACHE, key[:2])
        out = os.path.join(shard, f"{key}.webp")
        lock = lock_for(key)
        try:
            with lock.lock:
                if not os.path.exists(out):
                    if time.time() < boxart_down_until:
                        return None
                    os.makedirs(shard, exist_ok=True)
                    url = f"{BOXART_RAW}/{quote(boxart_repo_slug(repo))}/master/Named_Boxarts/{quote(name)}.png"
                    with tempfile.TemporaryDirectory(dir=CACHE, prefix=".work-") as work:
                        src = os.path.join(work, "boxart.png")
                        try:
                            data = http_get(url)
                        except urllib.error.HTTPError as e:
                            if e.code == 404:
                                continue
                            log(f"box art for {rom_path!r}: GitHub answered {e.code}")
                            boxart_github_down()
                            return None
                        except OSError as e:  # URLError, timeouts, resets
                            log(f"box art for {rom_path!r}: GitHub unreachable: {e}")
                            boxart_github_down()
                            return None
                        with open(src, "wb") as f:
                            f.write(data)
                        dst = os.path.join(work, "thumb.webp")
                        with render_slots:
                            vips_thumbnail(src, dst, size)
                        os.replace(dst, out)
                else:
                    now = time.time()
                    if now - os.stat(out).st_mtime > TOUCH_AFTER:
                        os.utime(out, (now, now))
        except Exception as e:  # noqa: BLE001
            # e.g. an image vips can't read: no negative entry, try again next time
            log(f"box art for {rom_path!r} failed: {e}")
            return None
        finally:
            release(key, lock)
        return out, key

    # Only remember "none" when every index could be checked
    if not unavailable:
        os.makedirs(os.path.dirname(miss), exist_ok=True)
        open(miss, "w").close()
    return None


def lock_for(key: str) -> KeyLock:
    with key_locks_lock:
        lock = key_locks.get(key)
        if lock is None:
            lock = key_locks[key] = KeyLock(threading.Lock(), 0)
        lock.users += 1
        return lock


def release(key: str, lock: KeyLock) -> None:
    with key_locks_lock:
        lock.users -= 1
        if lock.users == 0:
            del key_locks[key]


def get_thumbnail(src: str, kind: str, size: str) -> tuple[str, str] | None:
    """Returns (path, etag), or None if the file can't be thumbnailed"""
    st = os.stat(src)
    key = hashlib.sha256(f"{src}\0{st.st_mtime_ns}\0{st.st_size}\0{size}".encode()).hexdigest()
    shard = os.path.join(CACHE, key[:2])
    out = os.path.join(shard, f"{key}.webp")
    failed = os.path.join(shard, f"{key}.failed")

    lock = lock_for(key)
    try:
        with lock.lock:
            if os.path.exists(failed):
                return None
            if not os.path.exists(out):
                os.makedirs(shard, exist_ok=True)
                with render_slots:
                    try:
                        render(src, kind, size, out)
                    except Exception as e:  # noqa: BLE001
                        log(f"thumbnail failed for {src!r}: {e}")
                        open(failed, "w").close()
                        return None
            else:
                now = time.time()
                if now - os.stat(out).st_mtime > TOUCH_AFTER:
                    os.utime(out, (now, now))
    finally:
        release(key, lock)
    return out, key


def prune_loop() -> None:
    while True:
        cutoff = time.time() - PRUNE_AFTER
        removed = 0
        for dirpath, dirnames, filenames in os.walk(CACHE):
            for name in dirnames:
                work = os.path.join(dirpath, name)
                # Leftovers of renders interrupted by a restart (live ones are minutes old at most)
                try:
                    if name.startswith(".work-") and os.stat(work).st_mtime < time.time() - 3600:
                        shutil.rmtree(work, ignore_errors=True)
                except FileNotFoundError:
                    pass
            dirnames[:] = [d for d in dirnames if not d.startswith(".work-")]
            for name in filenames:
                path = os.path.join(dirpath, name)
                try:
                    if os.stat(path).st_mtime < cutoff:
                        os.unlink(path)
                        removed += 1
                except FileNotFoundError:
                    pass
        if removed:
            log(f"pruned {removed} stale cache entries")
        time.sleep(86400)


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, format: str, *args: object) -> None:
        pass

    def fail(self, code: int) -> None:
        self.send_response(code)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_GET(self) -> None:
        url = urlparse(self.path)
        path = url.path
        if not path.startswith(PREFIX):
            self.fail(404)
            return
        size, _, rel = unquote(path[len(PREFIX):]).partition("/")
        if size not in SIZES or "\0" in rel:
            self.fail(400)
            return
        boxart = parse_qs(url.query).get("boxart", [None])[0]
        if boxart is not None and boxart not in BOXART_REPOS:
            self.fail(400)
            return

        src = os.path.realpath("/" + rel)
        if not src.startswith(ROOT + "/"):
            self.fail(403)
            return

        ext = src.rsplit(".", 1)[-1].lower() if "." in os.path.basename(src) else ""
        kind = "video" if ext in VIDEO_EXTS else "image" if ext in IMAGE_EXTS else None
        if kind is None and boxart is None:
            self.fail(404)
            return

        try:
            if not os.path.isfile(src):
                self.fail(404)
                return
            if boxart is not None:
                result = get_boxart(boxart, src, size)
            elif kind is not None:
                result = get_thumbnail(src, kind, size)
            else:  # ruled out above
                self.fail(404)
                return
        except (FileNotFoundError, NotADirectoryError):
            self.fail(404)
            return
        except PermissionError:
            self.fail(403)
            return
        if result is None:
            self.fail(404)
            return

        out, etag = result
        etag = f'"{etag}"'
        if self.headers.get("If-None-Match") == etag:
            self.send_response(304)
            self.send_header("ETag", etag)
            self.end_headers()
            return

        with open(out, "rb") as f:
            data = f.read()
        self.send_response(200)
        self.send_header("Content-Type", "image/webp")
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "private, max-age=86400")
        self.send_header("ETag", etag)
        self.end_headers()
        self.wfile.write(data)


def main() -> None:
    threading.Thread(target=prune_loop, daemon=True).start()
    server = ThreadingHTTPServer((LISTEN_HOST, int(LISTEN_PORT)), Handler)
    server.daemon_threads = True
    log(f"serving thumbnails of {ROOT} from {CACHE} on {LISTEN_HOST}:{LISTEN_PORT}")
    server.serve_forever()


if __name__ == "__main__":
    main()
