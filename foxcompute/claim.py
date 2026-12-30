#!/usr/bin/env python3
"""Claims a part of one of foxcompute's machines and opens an SSH session there.

    claim.py --cpu 8 --ram 16 --time 2h
    claim.py --cpu 4 --ram 8 --gpu -- nvidia-smi
    claim.py --os macos -- xcodebuild -version

The session is a login made for the claim, with an empty home. When the session (or the
command) ends, or this script does, the claim is released: whatever still runs there is
killed, and its files are deleted, so copy out what you need before.

It logs in with an SSH key made for the occasion, or with one of yours (--key). The hub's
token is one from its admin page, in $FOXCOMPUTE_TOKEN or ~/.config/foxcompute/token.
"""

import argparse
import getpass
import http.client
import json
import os
import re
import shlex
import signal
import socket
import subprocess
import sys
import tempfile
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass
from datetime import datetime
from pathlib import Path
from types import FrameType
from typing import Any

HUB = "https://compute.foxden.network"
TOKEN_FILE = Path("~/.config/foxcompute/token")
SIGNALS = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)


class Failed(Exception):
    """Something the user is told without a traceback."""


@dataclass
class Granted:
    """A claim, and its login once there is one."""

    id: str
    state: str
    node: str
    expires: datetime
    ssh: str
    known_hosts: str
    problem: str
    next: str

    @staticmethod
    def of(answer: dict[str, Any]) -> "Granted":
        claim = answer["claim"]
        return Granted(
            id=str(claim["id"]),
            state=str(claim["state"]),
            node=str(claim.get("node", "")),
            expires=datetime.fromisoformat(str(claim["expires"])),
            ssh=str(answer.get("ssh", "")),
            known_hosts=str(answer.get("known_hosts", "")),
            problem=str(answer.get("problem", "")),
            next=str(answer["next"]),
        )


class NoRedirect(urllib.request.HTTPRedirectHandler):
    """Never takes the token to where a redirect points."""

    def redirect_request(self, *_args: object) -> None:
        return None


class Hub:
    """The hub's HTTP API, documented at /v1/docs there."""

    def __init__(self, url: str, token: str) -> None:
        self.url = url.rstrip("/")
        self.token = token
        self.opener = urllib.request.build_opener(NoRedirect)

    def call(self, method: str, path: str, body: dict[str, object] | None = None, timeout: float = 90) -> dict[str, Any]:
        request = urllib.request.Request(
            self.url + path,
            method=method,
            data=None if body is None else json.dumps(body).encode(),
            headers={
                "Authorization": f"Bearer {self.token}",
                "Content-Type": "application/json",
                "User-Agent": "foxcompute-claim",
            },
        )
        try:
            with self.opener.open(request, timeout=timeout) as response:
                answer = json.load(response)
        except urllib.error.HTTPError as e:
            text = e.read().decode(errors="replace").strip()
            try:
                why = str(json.loads(text)["error"])
            except (ValueError, KeyError, TypeError):
                why = f"it answered {e.code} {e.reason}"
            raise Failed(f"the hub refused: {why}") from e
        except (OSError, http.client.HTTPException, ValueError) as e:
            raise Failed(f"can't talk to {self.url}: {e}") from e
        if not isinstance(answer, dict):
            raise Failed(f"{self.url} doesn't answer like foxcompute")
        return answer

    def wait(self, claim_id: str) -> Granted:
        """Returns once it has a login or is over, or after 50 seconds."""
        return Granted.of(self.call("GET", f"/v1/claims/{urllib.parse.quote(claim_id, safe='')}"))

    def release(self, claim_id: str) -> None:
        self.call("DELETE", f"/v1/claims/{urllib.parse.quote(claim_id, safe='')}", timeout=20)


def say(text: str) -> None:
    print(text, file=sys.stderr, flush=True)


def minutes(text: str) -> int:
    """2h, 90m, 1h30m, or just minutes."""
    match = re.fullmatch(r"(?:(\d+)h)?(?:(\d+)m?)?", text.strip().lower())
    if match is None or not any(match.groups()):
        raise argparse.ArgumentTypeError(f"{text!r} isn't a time like 2h, 90m or 1h30m")
    total = int(match[1] or 0) * 60 + int(match[2] or 0)
    if not 1 <= total <= 24 * 60:
        raise argparse.ArgumentTypeError("a claim lasts from 1 minute to 24 hours")
    return total


def arguments() -> argparse.Namespace:
    description, _, epilog = (__doc__ or "").partition("\n\n")
    p = argparse.ArgumentParser(description=description, epilog=epilog, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("-t", "--time", type=minutes, default=120, metavar="TIME", help="how long, such as 2h, 90m or 1h30m (default: 2h)")
    p.add_argument("-c", "--cpu", type=int, default=4, metavar="THREADS", help="CPU threads reserved for you (default: 4)")
    p.add_argument("-r", "--ram", type=float, default=8, metavar="GB", help="memory reserved for you (default: 8)")
    p.add_argument("-g", "--gpu", action="store_true", help="use the machine's GPUs, shared with others who asked for them")
    p.add_argument("--vram", type=float, metavar="GB", help="a GPU with at least this much memory (implies --gpu)")
    p.add_argument("--limit-cpu", type=float, metavar="THREADS", help="most you may use while they're idle (default: 1.5 times --cpu)")
    p.add_argument("--limit-ram", type=float, metavar="GB", help="most you may use while nobody else needs it (default: 1.25 times --ram)")
    p.add_argument("-n", "--node", help="this machine, instead of the best one")
    p.add_argument("--os", choices=("linux", "macos"), help="what the machine runs (default: linux)")
    p.add_argument("-u", "--untrusted", action="store_true", help="for code you don't trust: with the internet, but without the LAN and the machine's localhost")
    p.add_argument("--no-queue", action="store_true", help="fail if there's no room, instead of waiting for it")
    p.add_argument("-k", "--key", type=Path, metavar="FILE", help="log in with this SSH key (its .pub file), instead of one made for the claim")
    p.add_argument("-p", "--purpose", default="manual session", help="what it's for, which others see")
    p.add_argument("--hub", default=os.environ.get("FOXCOMPUTE_HUB", HUB), metavar="URL", help=argparse.SUPPRESS)
    p.add_argument("command", nargs="*", help="run this instead of a shell; put -- before it")
    return p.parse_args()


def read_token() -> str:
    token = os.environ.get("FOXCOMPUTE_TOKEN", "").strip()
    if token:
        return token
    try:
        return TOKEN_FILE.expanduser().read_text().strip()
    except OSError as e:
        raise Failed(f"no token: make one on the hub's admin page, and put it into {TOKEN_FILE} or $FOXCOMPUTE_TOKEN") from e


def ssh_key(given: Path | None, directory: Path) -> tuple[Path, str]:
    """The file for ssh -i, and the public key."""
    if given is None:
        key = directory / "key"
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "foxcompute", "-f", str(key)], check=True)
        return key, (directory / "key.pub").read_text().strip()
    # Only ever the public half, even if given the other one
    given = given.expanduser()
    public = given if given.suffix == ".pub" else given.with_name(given.name + ".pub")
    try:
        text = public.read_text().strip()
    except (OSError, UnicodeDecodeError) as e:
        raise Failed(f"can't read the public key {public}: {e}") from e
    if "PRIVATE KEY" in text:
        raise Failed(f"{public} is a private key")
    private = public.with_suffix("")
    # Without the private key there, ssh looks for it in the agent
    return (private if private.exists() else public), text


def want(args: argparse.Namespace, public_key: str) -> dict[str, object]:
    body: dict[str, object] = {
        "agent": f"{getpass.getuser()}@{socket.gethostname()} (by hand)",
        "purpose": args.purpose,
        "threads": args.cpu,
        "memory_gb": args.ram,
        "minutes": args.time,
        "ssh_key": public_key,
        "no_queue": args.no_queue,
        "no_wait": True,
    }
    if args.gpu or args.vram is not None:
        body["gpu"] = True
    if args.untrusted:
        body["untrusted"] = True
    for name, value in (
        ("vram_gb", args.vram),
        ("limit_threads", args.limit_cpu),
        ("limit_memory_gb", args.limit_ram),
        ("node", args.node),
        ("os", args.os),
    ):
        if value is not None:
            body[name] = value
    return body


def ready(hub: Hub, granted: Granted) -> Granted:
    """Waits for room, and then for the login."""
    told = ""
    while not granted.ssh:
        if granted.state != told:
            told = granted.state
            if told == "queued":
                say("No room yet, waiting for it. Ctrl-C gives up.")
            elif told == "active":
                say(f"Got {granted.node}, waiting for the login ...")
        granted = hub.wait(granted.id)
        if granted.problem:
            raise Failed(f"{granted.node}: {granted.problem}")
        if granted.state not in ("queued", "active"):
            raise Failed(granted.next)
    return granted


def ssh_command(granted: Granted, key: Path, directory: Path, command: list[str]) -> list[str]:
    known_hosts = directory / "known_hosts"
    known_hosts.write_text(granted.known_hosts + "\n")
    program, *rest = shlex.split(granted.ssh)
    if program != "ssh":
        raise Failed(f"the hub's login isn't an ssh command: {granted.ssh}")
    options = [
        "-i", str(key),
        "-o", "IdentitiesOnly=yes",
        "-o", f'UserKnownHostsFile="{known_hosts}"',
        "-o", "StrictHostKeyChecking=yes",
        # Not over a connection to an earlier claim with the same login
        "-o", "ControlPath=none",
        "-o", "ServerAliveInterval=15",
    ]  # fmt: skip
    if command and sys.stdin.isatty() and sys.stdout.isatty():
        options.append("-t")
    return [program, *options, *rest, *command]


def session(hub: Hub, granted: Granted, ssh: list[str], interactive: bool) -> int:
    """Runs ssh, again if the connection was lost: releasing the claim deletes everything."""
    while True:
        code = subprocess.call(ssh)
        if code != 255 or not interactive or not sys.stdin.isatty():
            return code
        try:
            granted = hub.wait(granted.id)
        except Failed as e:
            say(str(e))
        else:
            if granted.state != "active":
                raise Failed(granted.next)
        try:
            answer = input("The connection was lost. Connect again? Otherwise the claim is released, and its files are deleted. [Y/n] ")
        except EOFError:
            return code
        if answer.strip().lower().startswith("n"):
            return code


def stop(number: int, _frame: FrameType | None) -> None:
    raise SystemExit(128 + number)


def run(args: argparse.Namespace) -> int:
    hub = Hub(args.hub, read_token())
    claim_id = ""
    with tempfile.TemporaryDirectory(prefix="foxcompute-") as name:
        directory = Path(name)
        key, public_key = ssh_key(args.key, directory)
        body = want(args, public_key)
        try:
            # A claim whose ID never got here couldn't be released
            signal.pthread_sigmask(signal.SIG_BLOCK, SIGNALS)
            try:
                granted = Granted.of(hub.call("POST", "/v1/claims", body, timeout=30))
                claim_id = granted.id
            finally:
                signal.pthread_sigmask(signal.SIG_UNBLOCK, SIGNALS)
            granted = ready(hub, granted)
            say(
                f"{granted.node}: {args.cpu} threads and {args.ram:g} GB until {granted.expires.astimezone():%a %H:%M}. "
                "When you leave, everything there is deleted."
            )
            return session(hub, granted, ssh_command(granted, key, directory, args.command), not args.command)
        finally:
            if claim_id:
                for s in SIGNALS:
                    signal.signal(s, signal.SIG_IGN)
                try:
                    hub.release(claim_id)
                    say("Released the claim.")
                except Failed as e:
                    say(f"Couldn't release the claim {claim_id}, end it on {hub.url}: {e}")


def main() -> int:
    args = arguments()
    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGHUP, stop)
    try:
        return run(args)
    except KeyboardInterrupt:
        return 130
    except (Failed, subprocess.CalledProcessError, FileNotFoundError) as e:
        say(f"claim.py: {e}")
        return 1


if __name__ == "__main__":
    sys.exit(main())
