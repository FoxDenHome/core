"""Apps on the console itself: foxIngress, foxMail, the rack dashboard and the
NTP server (flake output udmApps, nix/modules/lib/udm.nix).

Unlike the other sections this goes over SSH (UNIFI_SSH, default
root@<UNIFI_HOST without port>), not the Network API. The bundle nix builds
holds each app's static arm64 binary, config and systemd unit. It's copied to
its root (/data/foxden, which survives firmware updates) and the units into
/etc/systemd/system, with a copy in <root>/units. The console's systemd runs
each app in a network namespace of its own, on a veth bridged into its VLAN
(nix/files/udm-netns.sh), except ntpd, which runs in the console's own.

foxden-restore.service runs <root>/restore.sh (nix/files/udm-restore.sh) at
every boot: it puts back the apps' users, root's SSH keys nix declares (a
marked block of /root/.ssh/authorized_keys) and the units from that copy, so
the apps and SSH come back on their own after a firmware update.

Secrets (an app's `secrets` in the manifest, a sops file under
unifi/secrets/) become /data/foxden/secrets/<app>.env, mode 0600.

Compared by content hash: an app whose files, unit or secrets differ, or
whose unit isn't enabled and running, is reinstalled and restarted. Apps nix no longer has
are stopped and removed, except their data/<app>, which is kept.
"""

import hashlib
import io
import json
import shlex
import tarfile
from collections.abc import Callable
from dataclasses import dataclass, field
from os import environ
from pathlib import Path
from subprocess import PIPE, CalledProcessError, check_output, run

from . import nix, sync

KIND = "app"
BASE = "base"
SECRETS_DIR = Path(__file__).resolve().parent.parent / "secrets"
UNITS = "/etc/systemd/system"
# Shared by every app, installed before them
BASE_FILES = (
    "netns.sh",
    "restore.sh",
    "users",
    "ssh/authorized_keys",
    "units/foxden-netns@.service",
    "units/foxden-netns-check.service",
    "units/foxden-netns-check.timer",
    "units/foxden-restore.service",
)
CHECK_TIMER = "foxden-netns-check.timer"
RESTORE_UNIT = "foxden-restore.service"
AUTHORIZED_KEYS = "/root/.ssh/authorized_keys"
# What STATE_SCRIPT calls the hash of the foxden block of AUTHORIZED_KEYS
KEYS_BLOCK = f"{AUTHORIZED_KEYS}#foxden"


@dataclass
class App:
    name: str
    uid: int
    unit: str
    # Bundle path => content
    files: dict[str, bytes]
    secrets: bytes | None = field(default=None, repr=False)


@dataclass
class Context:
    ssh: str
    root: str
    base: dict[str, bytes]
    apps: dict[str, App]


def ssh_target() -> str:
    if environ.get("UNIFI_SSH"):
        return environ["UNIFI_SSH"]
    host = environ.get("UNIFI_HOST", "router.foxden.network")
    if host.startswith("["):
        host = host[1 : host.index("]")]
    elif host.count(":") == 1:
        host = host.split(":")[0]
    return f"root@{host}"


def remote(target: str, script: str, stdin: bytes = b"") -> str:
    """Runs script with sh on the console"""
    cmd = ["ssh", "-o", "BatchMode=yes", target, "sh -c " + shlex.quote(script)]
    proc = run(cmd, check=False, input=stdin, stdout=PIPE)
    if proc.returncode != 0:
        # What the script printed (journalctl of a unit that didn't start)
        print(proc.stdout.decode(), end="")
        raise CalledProcessError(proc.returncode, cmd[:4])
    return proc.stdout.decode()


def _sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def render_env(secrets: dict[str, str]) -> bytes:
    """A systemd EnvironmentFile. Single quotes: no escapes or expansion."""
    lines = []
    for key, value in sorted(secrets.items()):
        if not key.isidentifier():
            raise ValueError(f"Bad environment variable name {key!r}")
        if not isinstance(value, str) or "'" in value or "\n" in value:
            raise ValueError(f"Secret {key} must be a one-line string without '")
        lines.append(f"{key}='{value}'\n")
    return "".join(lines).encode()


def load_secrets(name: str) -> bytes:
    path = SECRETS_DIR / name
    if not path.exists():
        raise FileNotFoundError(f"{path} is missing, create it with: sops {path}")
    out = check_output(
        ["sops", "decrypt", "--output-type", "json", str(path)], text=True
    )
    return render_env(json.loads(out))


def read_bundle(
    bundle: Path, secrets_loader: Callable[[str], bytes] = load_secrets
) -> Context:
    manifest = json.loads((bundle / "manifest.json").read_text())
    base = {rel: (bundle / rel).read_bytes() for rel in BASE_FILES}
    apps: dict[str, App] = {}
    for name, info in manifest["apps"].items():
        files = {
            str(p.relative_to(bundle)): p.read_bytes()
            for p in sorted((bundle / "apps" / name).rglob("*"))
            if p.is_file()
        }
        files[f"units/{info['unit']}"] = (bundle / "units" / info["unit"]).read_bytes()
        secrets = secrets_loader(info["secrets"]) if info.get("secrets") else None
        apps[name] = App(name, info["uid"], info["unit"], files, secrets)
    return Context(ssh_target(), manifest["root"], base, apps)


def _remote_paths(root: str, rel: str) -> tuple[str, ...]:
    """Where a bundle path lives on the console: a unit both in
    /etc/systemd/system and in the copy restore.sh restores it from"""
    if rel.startswith("units/"):
        return (f"{UNITS}/{rel.removeprefix('units/')}", f"{root}/{rel}")
    return (f"{root}/{rel}",)


STATE_SCRIPT = """
root={root}
if [ -d "$root" ]; then
    find "$root" -path "$root/data" -prune -o -path "$root/.staging*" -prune \\
        -o -type f -print0 | xargs -0r sha256sum
fi
for f in {units}/foxden-*; do [ -f "$f" ] && sha256sum "$f"; done
if [ -f {keys} ]; then
    echo "$(sed -n '/^# BEGIN foxden /,/^# END foxden$/{{//!p}}' {keys} \\
        | sha256sum | cut -d' ' -f1)  {keys}#foxden"
fi
for f in {units}/foxden-*.service; do
    [ -f "$f" ] || continue
    u=$(basename "$f")
    case "$u" in *@.service) continue ;; esac
    echo "unit $u $(systemctl is-active "$u") $(systemctl is-enabled "$u" 2>/dev/null)"
done
for u in {timer} {restore}; do
    echo "unit $u $(systemctl is-active "$u") $(systemctl is-enabled "$u" 2>/dev/null)"
done
true
"""


@dataclass
class Live:
    # Path on the console => sha256
    files: dict[str, str]
    # Unit => (active, enabled)
    units: dict[str, tuple[str, str]]


def parse_live(out: str) -> Live:
    files: dict[str, str] = {}
    units: dict[str, tuple[str, str]] = {}
    for line in out.splitlines():
        if line.startswith("unit "):
            parts = line.split()
            units[parts[1]] = (
                parts[2] if len(parts) > 2 else "",
                parts[3] if len(parts) > 3 else "",
            )
        elif line.strip():
            digest, path = line.split(None, 1)
            files[path.strip()] = digest
    return Live(files, units)


def fetch_live(context: Context) -> Live:
    script = STATE_SCRIPT.format(
        root=shlex.quote(context.root),
        units=UNITS,
        timer=CHECK_TIMER,
        restore=RESTORE_UNIT,
        keys=AUTHORIZED_KEYS,
    )
    return parse_live(remote(context.ssh, script))


def _diff(context: Context, files: dict[str, bytes], live: Live) -> list[str]:
    out = []
    for rel, data in files.items():
        if any(
            live.files.get(path) != _sha(data)
            for path in _remote_paths(context.root, rel)
        ):
            out.append(rel)
    return out


def _running(live: Live, unit: str) -> bool:
    return live.units.get(unit, ("", ""))[0] == "active" and live.units.get(
        unit, ("", "")
    )[1] in ("enabled", "static")


def desired_changes(context: Context, live: Live) -> list[sync.Change]:
    changes: list[sync.Change] = []
    diff = _diff(context, context.base, live)
    if live.files.get(KEYS_BLOCK) != _sha(context.base["ssh/authorized_keys"]):
        diff.append(AUTHORIZED_KEYS)
    for unit in (CHECK_TIMER, RESTORE_UNIT):
        if not _running(live, unit):
            diff.append(unit)
    if diff:
        changes.append(sync.Change(KIND, sync.UPDATE, BASE, None, BASE, diff))

    for name, app in sorted(context.apps.items()):
        unit_path = f"{UNITS}/{app.unit}"
        diff = _diff(context, app.files, live)
        if app.secrets is not None:
            secrets_path = f"{context.root}/secrets/{name}.env"
            if live.files.get(secrets_path) != _sha(app.secrets):
                diff.append("secrets")
        if not _running(live, app.unit):
            diff.append("not running")
        if unit_path not in live.files and not any(
            p.startswith(f"{context.root}/apps/{name}/") for p in live.files
        ):
            changes.append(sync.Change(KIND, sync.CREATE, name, None, name))
        elif diff:
            changes.append(sync.Change(KIND, sync.UPDATE, name, None, name, diff))

    known = {app.unit for app in context.apps.values()}
    known |= {rel.removeprefix("units/") for rel in context.base}
    removed = set()
    for path in live.files:
        for units in (UNITS, f"{context.root}/units"):
            unit = path.removeprefix(f"{units}/")
            if (
                path.startswith(f"{units}/foxden-")
                and unit.endswith(".service")
                and unit not in known
            ):
                removed.add(unit.removeprefix("foxden-").removesuffix(".service"))
    for name in sorted(removed):
        changes.append(sync.Change(KIND, sync.DELETE, name, None, name))
    return changes


def plan(bundle: Path | None = None) -> tuple[sync.Plan, Context]:
    if bundle is None:
        bundle = nix.build("udmApps")
    context = read_bundle(bundle)
    return sync.Plan(desired_changes(context, fetch_live(context))), context


def _tar(members: dict[str, tuple[bytes, int]]) -> bytes:
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as tar:
        for path, (data, mode) in sorted(members.items()):
            info = tarfile.TarInfo(path)
            info.size = len(data)
            info.mode = mode
            tar.addfile(info, io.BytesIO(data))
    return buf.getvalue()


def _mode(rel: str) -> int:
    executable = (rel.startswith("apps/") and "/bin/" in rel) or rel in (
        "netns.sh",
        "restore.sh",
    )
    return 0o755 if executable else 0o644


BASE_SCRIPT = """
set -eu
root={root}
mkdir -p "$root"
staging=$(mktemp -d "$root/.staging.XXXXXX")
trap 'rm -rf "$staging"' EXIT
tar -x -C "$staging" --no-same-owner
install -m 0755 "$staging/netns.sh" "$root/netns.sh"
install -m 0755 "$staging/restore.sh" "$root/restore.sh"
install -m 0644 "$staging/users" "$root/users"
install -D -m 0644 "$staging/ssh/authorized_keys" "$root/ssh/authorized_keys"
for u in "$staging"/units/*; do
    install -m 0644 "$u" {units}/
    install -D -m 0644 "$u" "$root/units/$(basename "$u")"
done
systemctl daemon-reload
systemctl enable --now {timer}
systemctl enable {restore}
# Runs restore.sh now too: users, SSH keys
systemctl restart {restore}
"""

INSTALL_SCRIPT = """
set -eu
root={root}
app={app}
uid={uid}
unit={unit}
user="foxden-$app"
getent group "$user" >/dev/null || groupadd --system --gid "$uid" "$user"
getent passwd "$user" >/dev/null || useradd --system --uid "$uid" --gid "$uid" \
    --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$user"
mkdir -p "$root/apps" "$root/secrets" "$root/data/$app"
chmod 0700 "$root/secrets" "$root/data/$app"
chown "$uid:$uid" "$root/data/$app"
staging=$(mktemp -d "$root/.staging.XXXXXX")
trap 'rm -rf "$staging"' EXIT
tar -x -C "$staging" --no-same-owner
net_changed=0
cmp -s "$staging/apps/$app/net.env" "$root/apps/$app/net.env" || net_changed=1
# The app runs on until the restart below. Stopping it here instead would make
# foxIngress lose its connections, which only a restart keeps.
if [ -f "$staging/secrets/$app.env" ]; then
    install -m 0600 "$staging/secrets/$app.env" "$root/secrets/$app.env"
else
    rm -f "$root/secrets/$app.env"
fi
rm -rf "$root/apps/$app.old"
if [ -d "$root/apps/$app" ]; then mv "$root/apps/$app" "$root/apps/$app.old"; fi
mv "$staging/apps/$app" "$root/apps/$app"
rm -rf "$root/apps/$app.old"
install -m 0644 "$staging/units/$unit" {units}/
install -D -m 0644 "$staging/units/$unit" "$root/units/$unit"
systemctl daemon-reload
if [ "$net_changed" = 1 ] && systemctl -q is-active "foxden-netns@$app.service"; then
    systemctl restart "foxden-netns@$app.service"
fi
systemctl enable "$unit"
systemctl restart "$unit"
sleep 3
systemctl -q is-active "$unit" || {{
    journalctl -u "$unit" -n 30 --no-pager
    exit 1
}}
"""

REMOVE_SCRIPT = """
set -eu
root={root}
app={app}
unit={unit}
systemctl disable --now "$unit" 2>/dev/null || true
systemctl stop "foxden-netns@$app.service" 2>/dev/null || true
rm -f {units}/"$unit" "$root/units/$unit" "$root/secrets/$app.env"
rm -rf "$root/apps/$app"
systemctl daemon-reload
userdel "foxden-$app" 2>/dev/null || true
groupdel "foxden-$app" 2>/dev/null || true
"""


def apply(change: sync.Change, context: Context) -> str | None:
    root = shlex.quote(context.root)
    if change.key == BASE:
        payload = _tar({rel: (data, _mode(rel)) for rel, data in context.base.items()})
        remote(
            context.ssh,
            BASE_SCRIPT.format(
                root=root, units=UNITS, timer=CHECK_TIMER, restore=RESTORE_UNIT
            ),
            payload,
        )
        return None

    name = change.key
    if change.action == sync.DELETE:
        remote(
            context.ssh,
            REMOVE_SCRIPT.format(
                root=root,
                app=shlex.quote(name),
                unit=shlex.quote(f"foxden-{name}.service"),
                units=UNITS,
            ),
        )
        return f"kept {context.root}/data/{name}"

    app = context.apps[name]
    members = {rel: (data, _mode(rel)) for rel, data in app.files.items()}
    if app.secrets is not None:
        members[f"secrets/{name}.env"] = (app.secrets, 0o600)
    remote(
        context.ssh,
        INSTALL_SCRIPT.format(
            root=root,
            app=shlex.quote(name),
            uid=app.uid,
            unit=shlex.quote(app.unit),
            units=UNITS,
        ),
        _tar(members),
    )
    return None


def sort_key(change: sync.Change) -> tuple[int, str]:
    """The shared files first, removals last"""
    if change.key == BASE:
        return (0, "")
    return (2 if change.action == sync.DELETE else 1, change.key)
