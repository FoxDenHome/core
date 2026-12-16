#!/usr/bin/env python3
"""Push a firmware image to tinytime over HTTP and wait for it to come back.

    TT_OTA_PASSWORD=... tools/ota.py <host> [image] [--version VERSION]

image defaults to .pio/build/p4/firmware.bin. The version to wait for
defaults to the one in the image's app descriptor. Exits non-zero if the
upload is refused or the device does not report that version in time.
See src/ota.c for the protocol.
"""

import argparse
import hashlib
import hmac
import os
import re
import sys
import time
import urllib.error
import urllib.request

# esp_app_desc_t follows the 24-byte image header and the first 8-byte
# segment header: magic, secure_version, reserv1[2], version[32], ...
APP_DESC_OFFSET = 24 + 8
APP_DESC_MAGIC = 0xABCD5432


def image_version(image: bytes) -> str:
    d = image[APP_DESC_OFFSET:]
    if int.from_bytes(d[0:4], "little") != APP_DESC_MAGIC:
        raise SystemExit("image has no app descriptor; is this firmware.bin?")
    return d[16:48].split(b"\0", 1)[0].decode()


def running_version(base: str) -> str | None:
    try:
        with urllib.request.urlopen(f"{base}/metrics", timeout=5) as r:
            m = re.search(r'tinytime_build_info\{version="([^"]*)"\}', r.read().decode())
            return m.group(1) if m else None
    except (OSError, urllib.error.URLError):
        return None


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("host")
    ap.add_argument("image", nargs="?", default=".pio/build/p4/firmware.bin")
    ap.add_argument("--version", help="version to wait for (default: from the image)")
    ap.add_argument("--timeout", type=int, default=180, help="seconds to wait for the device to come back")
    ap.add_argument("--force", action="store_true", help="upload even if that version is already running")
    args = ap.parse_args()

    password = os.environ.get("TT_OTA_PASSWORD", "")
    if not password:
        raise SystemExit("TT_OTA_PASSWORD is not set")

    with open(args.image, "rb") as f:
        image = f.read()
    want = args.version or image_version(image)
    base = f"http://{args.host}" if ":" not in args.host else f"http://[{args.host}]"

    have = running_version(base)
    print(f"device runs {have or '?'}, image is {want} ({len(image)} bytes)")
    if have == want and not args.force:
        print("already up to date")
        return 0

    with urllib.request.urlopen(f"{base}/ota/nonce", timeout=10) as r:
        nonce = r.read().decode().strip()
    digest = hashlib.sha256(image).hexdigest()
    auth = hmac.new(password.encode(), f"{nonce}:{digest}".encode(), hashlib.sha256).hexdigest()
    req = urllib.request.Request(
        f"{base}/ota",
        data=image,
        method="POST",
        headers={
            "Content-Type": "application/octet-stream",
            "X-Tinytime-Nonce": nonce,
            "X-Tinytime-Auth": auth,
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=120) as r:
            print(r.read().decode().strip())
    except urllib.error.HTTPError as e:
        print(f"upload refused: {e.code} {e.read().decode().strip()}", file=sys.stderr)
        return 1

    print("waiting for the device to come back")
    time.sleep(5)
    deadline = time.monotonic() + args.timeout
    while time.monotonic() < deadline:
        have = running_version(base)
        if have == want:
            print(f"device runs {want}")
            return 0
        time.sleep(3)
    print(f"device did not come back on {want} within {args.timeout} s (last seen: {have})", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
