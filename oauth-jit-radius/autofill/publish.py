#!/usr/bin/env python3
"""Signs the autofill extension on AMO (unlisted) and publishes it to FoxDen's package registry.

Release Firefox installs only signed extensions, and AMO doesn't serve an unlisted one to
anyone but its owner, so the signed .xpi goes into the Forgejo generic package registry
(foxden-radius-autofill/<version>/), which the workstations' Firefox policy
(nix/profiles/workstation/firefox.nix) and updates.json (the manifest's update_url) point at.

  publish.py check            updates.json and the manifest's update_url match package.json
  publish.py publish <zip>    sign <zip> (dist/, from `npm run build`) and publish it, once:
                              a version already in the registry is left alone, and one
                              already on AMO (a run that failed after signing) is downloaded
                              rather than uploaded again

publish needs AMO_JWT_ISSUER and AMO_JWT_SECRET (an AMO API key of the add-on's owner) and
FORGEJO_TOKEN (allowed to write FoxDen's packages).
"""

import base64
import hashlib
import hmac
import json
import os
import secrets
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent
GUID = "foxden-radius-autofill@foxden.network"
PACKAGE = "foxden-radius-autofill"
REGISTRY = f"https://git.foxden.network/api/packages/FoxDen/generic/{PACKAGE}"
UPDATE_URL = "https://git.foxden.network/FoxDen/core/raw/branch/main/oauth-jit-radius/autofill/updates.json"
AMO = "https://addons.mozilla.org/api/v5"
TIMEOUT = 900


def version() -> str:
    v: str = json.loads((HERE / "package.json").read_text())["version"]
    return v


def xpi_url(v: str) -> str:
    return f"{REGISTRY}/{v}/{PACKAGE}-{v}.xpi"


def updates(v: str) -> dict[str, Any]:
    return {"addons": {GUID: {"updates": [{"version": v, "update_link": xpi_url(v)}]}}}


def check() -> None:
    v = version()
    errors = []
    if json.loads((HERE / "updates.json").read_text()) != updates(v):
        errors.append(f"updates.json must offer {v} from {xpi_url(v)}:\n{json.dumps(updates(v), indent=2)}")
    gecko = json.loads((HERE / "manifest.json").read_text())["browser_specific_settings"]["gecko"]
    if gecko.get("update_url") != UPDATE_URL:
        errors.append(f"manifest.json's update_url must be {UPDATE_URL}")
    if errors:
        sys.exit("\n".join(errors))


def b64(data: bytes) -> str:
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode()


def amo_auth() -> str:
    """A JWT for one AMO request (AMO allows at most 5 minutes)."""
    now = int(time.time())
    header = b64(json.dumps({"alg": "HS256", "typ": "JWT"}).encode())
    claims = {"iss": os.environ["AMO_JWT_ISSUER"], "jti": secrets.token_hex(16), "iat": now, "exp": now + 60}
    signing_input = f"{header}.{b64(json.dumps(claims).encode())}"
    sig = hmac.new(os.environ["AMO_JWT_SECRET"].encode(), signing_input.encode(), hashlib.sha256).digest()
    return f"JWT {signing_input}.{b64(sig)}"


def amo(method: str, path: str, body: bytes | None = None, content_type: str | None = None) -> Any:
    req = urllib.request.Request(f"{AMO}{path}", data=body, method=method)
    req.add_unredirected_header("Authorization", amo_auth())
    if content_type:
        req.add_header("Content-Type", content_type)
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            return json.load(resp)
    except urllib.error.HTTPError as e:
        raise SystemExit(f"AMO {method} {path}: {e.code} {e.read().decode(errors='replace')}") from e


def amo_version(v: str) -> dict[str, Any] | None:
    req = urllib.request.Request(f"{AMO}/addons/addon/{GUID}/versions/v{v}/")
    req.add_unredirected_header("Authorization", amo_auth())
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            found: dict[str, Any] = json.load(resp)
            return found
    except urllib.error.HTTPError as e:
        if e.code == 404:
            return None
        raise SystemExit(f"AMO version {v}: {e.code} {e.read().decode(errors='replace')}") from e


def upload(zip_path: Path) -> str:
    boundary = secrets.token_hex(16)
    body = b"".join(
        [
            f'--{boundary}\r\nContent-Disposition: form-data; name="channel"\r\n\r\nunlisted\r\n'.encode(),
            f'--{boundary}\r\nContent-Disposition: form-data; name="upload"; filename="{zip_path.name}"\r\n'.encode(),
            b"Content-Type: application/zip\r\n\r\n",
            zip_path.read_bytes(),
            f"\r\n--{boundary}--\r\n".encode(),
        ]
    )
    uuid: str = amo("POST", "/addons/upload/", body, f"multipart/form-data; boundary={boundary}")["uuid"]
    deadline = time.monotonic() + TIMEOUT
    while time.monotonic() < deadline:
        status = amo("GET", f"/addons/upload/{uuid}/")
        if status["processed"]:
            if not status["valid"]:
                raise SystemExit(f"AMO rejected the upload:\n{json.dumps(status['validation'], indent=2)}")
            return uuid
        time.sleep(10)
    raise SystemExit("AMO didn't validate the upload in time")


def signed(v: str, zip_path: Path) -> bytes:
    found = amo_version(v)
    if found is None:
        print(f"Uploading {v} to AMO")
        found = amo("POST", f"/addons/addon/{GUID}/versions/", json.dumps({"upload": upload(zip_path)}).encode(), "application/json")
    else:
        print(f"{v} is on AMO already, downloading it")
    deadline = time.monotonic() + TIMEOUT
    while found["file"]["status"] != "public":
        if found["file"]["status"] == "disabled" or time.monotonic() > deadline:
            raise SystemExit(f"AMO hasn't signed {v}: file status {found['file']['status']}")
        time.sleep(15)
        found = amo("GET", f"/addons/addon/{GUID}/versions/{found['id']}/")
    req = urllib.request.Request(found["file"]["url"])
    req.add_unredirected_header("Authorization", amo_auth())
    with urllib.request.urlopen(req, timeout=120) as resp:
        data: bytes = resp.read()
        return data


def published(v: str) -> bool:
    try:
        with urllib.request.urlopen(urllib.request.Request(xpi_url(v), method="HEAD"), timeout=60):
            return True
    except urllib.error.HTTPError as e:
        if e.code == 404:
            return False
        raise


def publish(zip_path: Path) -> None:
    check()
    v = version()
    if published(v):
        print(f"{v} is published already")
        return
    xpi = signed(v, zip_path)
    req = urllib.request.Request(xpi_url(v), data=xpi, method="PUT")
    # The package registry takes the Actions JWT as a Basic password (as docker login
    # does), not as a Bearer token like the /api/v1 API
    basic = base64.b64encode(f"forgejo:{os.environ['FORGEJO_TOKEN']}".encode()).decode()
    req.add_header("Authorization", f"Basic {basic}")
    req.add_header("Content-Type", "application/x-xpinstall")
    try:
        with urllib.request.urlopen(req, timeout=120):
            pass
    except urllib.error.HTTPError as e:
        raise SystemExit(f"Registry PUT {xpi_url(v)}: {e.code} {e.read().decode(errors='replace')}") from e
    print(f"Published {xpi_url(v)}")


def main() -> None:
    match sys.argv[1:]:
        case ["check"]:
            check()
        case ["publish", zip_path]:
            publish(Path(zip_path))
        case _:
            sys.exit(__doc__)


if __name__ == "__main__":
    main()
