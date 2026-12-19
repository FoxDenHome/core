# Shared helpers, prepended to every VM test script.
import datetime as dt
import json
import os
import shlex
from typing import Any, Literal, Protocol, TypedDict, overload

OUT = os.environ.get("out", ".")
SW = "/run/current-system/sw/bin"


class GuestMachine(Protocol):
    """What these helpers use of the test driver's Machine (QemuMachine satisfies it)."""

    @property
    def name(self) -> str: ...
    def succeed(self, command: str, /) -> str: ...
    def execute(self, command: str, /) -> tuple[int, str]: ...
    def wait_until_succeeds(self, command: str, /, *, timeout: int) -> str: ...
    def sleep(self, secs: int | dt.timedelta, /) -> None: ...
    def log(self, msg: str, /) -> None: ...
    def send_key(self, key: str, /) -> None: ...
    def screenshot(self, filename: str, /) -> None: ...
    def copy_from_machine(self, source: str, /) -> None: ...


# An entry of `loginctl list-sessions --json=short`, as far as these tests read it
# ("class" is a keyword, hence the functional form)
LoginSession = TypedDict("LoginSession", {"session": str, "uid": int, "user": str, "class": str})


def save(name: str, text: object) -> None:
    with open(os.path.join(OUT, name), "w") as f:
        f.write(text if isinstance(text, str) else repr(text))


def login(
    machine: GuestMachine, user: str, password: str, width: int = 1280, height: int = 800, host: str = "localhost"
) -> tuple[int, dict[str, Any]]:
    """POST /login; returns (http_status, json_body)."""
    cmd = (
        f"curl -sk -o /tmp/login.json -w '%{{http_code}}' https://{host}/login"
        f" --data-urlencode username={shlex.quote(user)}"
        f" --data-urlencode password={shlex.quote(password)}"
        f" -d width={width} -d height={height}"
    )
    code = int(machine.succeed(cmd).strip())
    body = machine.succeed("cat /tmp/login.json")
    try:
        parsed: dict[str, Any] = json.loads(body) if body.strip() else {}
    except json.JSONDecodeError:
        parsed = {"raw": body}
    machine.log(f"login {user}: {code} {parsed}")
    return code, parsed


def token_for(machine: GuestMachine, user: str, password: str) -> str:
    """Log in (reusing the session if it exists) and return a fresh one-time RDP token."""
    code, body = login(machine, user, password)
    assert code == 200 and body.get("status") == "ok", (code, body)
    assert body["username"] == user and len(body["token"]) == 64, body
    token: str = body["token"]
    return token


def wait_for_agent(machine: GuestMachine, user: str) -> None:
    """Wait until user's session agent has registered with plsrdpd."""
    uid = machine.succeed(f"id -u {user}").strip()
    machine.wait_until_succeeds(f"systemctl --user -M {user}@ is-active plsrdp-agent.service", timeout=90)
    machine.wait_until_succeeds(
        f"journalctl -b -u plsrdpd.service -o cat | grep -E 'agent registered.* uid={uid}( |$)'", timeout=60
    )


def rdp(
    machine: GuestMachine, token: str, user: str, out: str, seconds: int = 5, min_updates: int = 1, actions: str = "",
    password: str | None = None, check: bool = True, width: int = 1280, height: int = 800, audio: bool = False,
    scale: int = 0,
) -> tuple[int, Any, str]:
    """Run plsrdp-testclient through the gateway. Returns (exit status, stats or None, stderr).

    The stats are the testclient's JSON, left as Any: the tests index them straight away,
    relying on check (or the exit status) to rule out the None.
    """
    cmd = (
        f"timeout {seconds + 120} plsrdp-testclient gateway --host localhost:443"
        f" --token {shlex.quote(token)} --username {shlex.quote(user)}"
        f" --width {width} --height {height} --scale {scale} --seconds {seconds} --min-updates {min_updates}"
        f" --out {out} --actions {shlex.quote(actions)}"
    )
    if password is not None:
        cmd += f" --password {shlex.quote(password)}"
    if audio:
        cmd += " --audio"
    status, output = machine.execute(f"{cmd} 2>/tmp/rdp.err")
    err = machine.succeed("cat /tmp/rdp.err")
    machine.log(f"testclient ({status}): {output}\n{err}")
    lines = output.strip().splitlines()
    stats = json.loads(lines[-1]) if lines and lines[-1].startswith("{") else None
    if check:
        assert status == 0, f"testclient failed ({status}): {err}"
    return status, stats, err


def plsrdp_sessions(machine: GuestMachine, user: str) -> list[str]:
    """IDs of user's logind sessions created by plsrdp (PAM service plsrdp), not closing."""
    out = machine.succeed("loginctl list-sessions --json=short")
    listed: list[LoginSession] = json.loads(out)
    ids = [s["session"] for s in listed if s["user"] == user]
    mine: list[str] = []
    for i in ids:
        props = machine.succeed(f"loginctl show-session {i} -p Service -p State --value").split()
        if props[0] == "plsrdp" and props[1] != "closing":
            mine.append(i)
    return mine


def agent_log(machine: GuestMachine, user: str, pattern: str) -> list[str]:
    """Lines of user's agent journal matching pattern."""
    uid = machine.succeed(f"id -u {user}").strip()
    return machine.succeed(
        f"journalctl -b _UID={uid} _SYSTEMD_USER_UNIT=plsrdp-agent.service -o cat | grep -E {shlex.quote(pattern)} || true"
    ).strip().splitlines()


@overload
def in_session(
    machine: GuestMachine, user: str, cmd: str, check: Literal[True] = True, timeout: int = 60
) -> str: ...
@overload
def in_session(machine: GuestMachine, user: str, cmd: str, check: Literal[False], timeout: int = 60) -> tuple[int, str]: ...
@overload
def in_session(machine: GuestMachine, user: str, cmd: str, check: bool, timeout: int = 60) -> str | tuple[int, str]: ...
def in_session(machine: GuestMachine, user: str, cmd: str, check: bool = True, timeout: int = 60) -> str | tuple[int, str]:
    """Run cmd as a transient unit of user's systemd manager (inherits WAYLAND_DISPLAY etc.).

    systemd resolves the executable without $PATH, hence the absolute paths; the timeout
    guards against clients blocking on a compositor socket that is not being served.
    """
    run = (
        f"systemd-run --user -M {user}@ --wait --pipe --quiet"
        f" -E PATH=/run/wrappers/bin:{SW}"
        f" -- {SW}/timeout {timeout} {SW}/sh -c {shlex.quote(cmd)}"
    )
    return (machine.succeed if check else machine.execute)(run)


def sessions(machine: GuestMachine) -> list[LoginSession]:
    listed: list[LoginSession] = json.loads(machine.succeed("loginctl list-sessions --json=short"))
    return listed


def user_sessions(machine: GuestMachine, user: str) -> list[LoginSession]:
    return [s for s in sessions(machine) if s["user"] == user and s["class"] == "user"]


def session_props(machine: GuestMachine, sid: str) -> dict[str, str]:
    out = machine.succeed(
        f"loginctl show-session {sid} -p Type -p Class -p Remote -p Seat -p State -p Service -p Active"
    )
    return {k: v for k, v in (line.split("=", 1) for line in out.strip().splitlines())}


def assert_no_coredumps(machine: GuestMachine) -> None:
    # coredumpctl exits 1 when the list is empty, so test the output, not the exit code.
    dumps = machine.succeed("coredumpctl list --no-pager --no-legend 2>/dev/null || true")
    assert dumps.strip() == "", f"processes dumped core:\n{dumps}"


def assert_no_failed_user_units(machine: GuestMachine, user: str) -> None:
    # Not `systemctl --failed`: startplasma runs reset-failed at startup, hiding earlier failures.
    uid = machine.succeed(f"id -u {user}").strip()
    failed = machine.succeed(
        f"journalctl -b _UID={uid} _COMM=systemd --no-pager -o cat | grep -E 'Failed with result|Main process exited, code=dumped'"
        # Except Plasma's D-Bus activation helper for the splash screen (plasma_waitforname
        # org.kde.KSplash): a call to the splash after it closed starts it, it waits 60 s
        # for a splash that never comes back, and exits 1. A startup race in Plasma that
        # shows under load; the splash itself (plasma-ksplash.service) is still checked.
        " | grep -v 'dbus-:[0-9.]*-org.kde.KSplash@[0-9]*.service: Failed with result' || true"
    )
    assert failed.strip() == "", f"{user}'s user units failed:\n{failed}"


def wait_for_plasma(machine: GuestMachine, user: str) -> None:
    machine.wait_until_succeeds(f"pgrep -u {user} -f bin/plasmashell", timeout=120)
    # Startup ends with the splash screen going away. Until then the screen is mostly one
    # colour, which under load (all VM tests at once) outlasted the fixed wait below.
    # (Asked of this user manager's journal: the finished oneshot is unloaded, and an
    # earlier session's manager may have logged the same.)
    uid = machine.succeed(f"id -u {user}").strip()
    machine.wait_until_succeeds(
        f"journalctl -b _PID=$(systemctl show -p MainPID --value user@{uid}.service)"
        " USER_UNIT=plasma-ksplash.service -o cat | grep -q '^Finished'",
        timeout=120,
    )
    # The shell needs a moment to finish loading its containments.
    machine.sleep(10)


def session_screenshot(machine: GuestMachine, user: str, name: str) -> None:
    """Screenshot the user's (virtual) desktop with spectacle and copy it into $out."""
    path = f"/tmp/{name}.png"
    machine.succeed(f"rm -f {path}")
    in_session(machine, user, f"spectacle -b -n -f -o {path}", check=False)
    # spectacle may return before the file is written.
    machine.wait_until_succeeds(f"test -s {path}", timeout=30)
    machine.copy_from_machine(path)


def collect(machine: GuestMachine, tag: str | None = None) -> None:
    """Dump journals, sessions, processes and a console screenshot into $out."""
    p = f"{machine.name}{'-' + tag if tag else ''}"
    for name, cmd in [
        ("journal.txt", "journalctl -b --no-pager -o short-precise"),
        ("sessions.txt", "loginctl list-sessions; echo; loginctl list-users"),
        ("ps.txt", "ps -eo user,pid,ppid,args"),
        ("failed-units.txt", "systemctl list-units --failed --no-pager; for u in $(loginctl list-users --json=short | jq -r '.[].user'); do echo \"== $u\"; systemctl --user -M $u@ list-units --failed --no-pager; done"),
        ("coredumps.txt", "coredumpctl list --no-pager"),
    ]:
        _, text = machine.execute(f"{cmd} 2>&1")
        save(f"{p}-{name}", text)
    try:
        machine.screenshot(f"{p}-console")
    except Exception as e:  # noqa: BLE001  # screenshots are best effort
        machine.log(f"screenshot failed: {e}")


def fgconsole(machine: GuestMachine) -> int:
    """The VT in front."""
    return int(machine.succeed("fgconsole").strip())


def session_prop(machine: GuestMachine, sid: str, prop: str) -> str:
    return machine.succeed(f"loginctl show-session {sid} -p {prop} --value").strip()


def desktop_of(machine: GuestMachine, user: str) -> str | None:
    """ID of user's graphical (wayland) session that is not closing, or None."""
    for s in user_sessions(machine, user):
        p = session_props(machine, s["session"])
        if p["Type"] == "wayland" and p["State"] != "closing":
            return s["session"]
    return None


def guard_log(machine: GuestMachine, pattern: str) -> bool:
    return machine.execute(f"journalctl -b -u plsrdp-guard.service -o cat | grep -E {shlex.quote(pattern)}")[0] == 0


def assert_seat_held(machine: GuestMachine, sid: str, guard_vt: int) -> None:
    """Nothing at the machine gets to session sid while plsrdp-guard holds the seat."""
    vt = int(session_prop(machine, sid, "VTNr"))
    for key in ["ctrl-alt-f1", "alt-f1", f"ctrl-alt-f{vt}", f"alt-f{vt}", "alt-left", "alt-right"]:
        machine.send_key(key)
        machine.sleep(dt.timedelta(milliseconds=500))
    machine.execute(f"timeout 5 chvt {vt}")
    machine.execute(f"timeout 5 loginctl activate {sid}")
    machine.sleep(2)
    assert fgconsole(machine) == guard_vt, f"VT {fgconsole(machine)} came to the front"
    assert session_prop(machine, sid, "Active") == "no"


def seat_marked_held(machine: GuestMachine) -> bool:
    """Whether plsrdp-guard's mark is there (Ctrl+Alt+Del does not reboot then)."""
    return machine.execute("test -e /run/plsrdp-guard/holding")[0] == 0
