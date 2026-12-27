#!/usr/bin/env python3
"""Installs or repairs one of our NixOS hosts from the live installer (README.md).

What the host needs is its foxDen.install.manifest (nix/modules/nixos/install.nix). A first
pass looks at what's there with everything opened read-only, and makes a plan of what's
missing. If nothing is, that's all it does. Otherwise a second pass does exactly what was
confirmed: each thing is checked again right before it's made, and whatever wasn't in the plan
stops it. Existing data is only ever erased after typing the name of what gets erased.
"""

from __future__ import annotations

import argparse
import contextlib
import getpass
import json
import os
import re
import secrets
import shutil
import signal
import ssl
import subprocess
import sys
import tempfile
import time
from collections.abc import Callable, Iterator, Mapping, Sequence
from dataclasses import dataclass, field
from datetime import datetime
from functools import partial
from pathlib import Path
from typing import Any, NoReturn, TypedDict, cast

DEFAULT_FLAKE = "git+https://git.foxden.network/FoxDen/core?dir=nix"
WORK = Path("/run/foxden-install")
EFIVARS = Path("/sys/firmware/efi/efivars")
GLOBAL_GUID = "8be4df61-93ca-11d2-aa0d-00e098032b8c"
SECURITY_GUID = "d719b2cb-3d3a-4596-a3bc-dad00e67656f"
ESP_TYPE = "C12A7328-F81F-11D2-BA4B-00A0C93EC93B"
TYPECODES = {"esp": "EF00", "luks": "8309", "raid": "FD00", "zfs": "BF01"}
LABELS = {"esp": "EFI system partition", "luks": "Linux LUKS", "raid": "Linux RAID", "zfs": "ZFS"}
UNITS = {"M": 1 << 20, "G": 1 << 30, "T": 1 << 40}
MIB = 1 << 20


class Content(TypedDict):
    type: str
    name: str | None
    uuid: str | None
    mount: str | None
    content: Content | None
    volumes: list[Part]


class Part(TypedDict):
    name: str | None
    size: str | None
    content: Content


class Disk(TypedDict):
    serial: str
    partitions: list[Part]


class Raid(TypedDict):
    uuid: str
    content: Content


# "class" is a keyword
Vdev = TypedDict("Vdev", {"class": "str | None", "type": str, "members": "list[str]"})


class Pool(TypedDict):
    vdevs: list[Vdev]
    options: dict[str, str]
    properties: dict[str, str]
    root: str
    rootProperties: dict[str, str]
    keyFile: str
    datasets: list[str]


class HostKey(TypedDict):
    path: str
    type: str
    bits: int | None


class Manifest(TypedDict):
    host: str
    hostId: str
    disks: dict[str, Disk]
    raids: dict[str, Raid]
    pools: dict[str, Pool]
    datasetMounts: dict[str, str]
    backups: bool
    bringupPasswordFile: str
    secureBoot: bool
    hostKeys: list[HostKey]
    sopsFiles: list[str]


class BlockDevice(TypedDict):
    path: str
    serial: str | None
    model: str | None
    size: int
    type: str
    rm: bool
    tran: str | None
    mountpoints: list[str | None]
    children: list[BlockDevice]


# Seconds that a repository gets to list its snapshots
LIST_TIMEOUT = 180


class Snapshot(TypedDict):
    id: str
    time: str
    paths: list[str]


@dataclass
class Backup:
    """A snapshot, and how to call restic for its repository"""

    repo: str
    environment: dict[str, str | None]
    args: list[str]
    uri: str
    snapshot: Snapshot
    size: int

    def __str__(self) -> str:
        size = f", {human(self.size)}" if self.size else ""
        return f"{self.snapshot['id'][:8]} of {self.snapshot['time'][:16].replace('T', ' ')} in {self.repo}{size}"


class Abort(Exception):
    """Ends the run with a message, after everything has been closed again."""


def run(
    *args: str | Path,
    data: bytes | None = None,
    check: bool = True,
    show: bool = False,
    env: Mapping[str, str | None] | None = None,
    timeout: float | None = None,
) -> subprocess.CompletedProcess[bytes]:
    """
    Runs a command. Its output is captured, or goes to the terminal with show. env is on top of
    ours, and None unsets. After timeout seconds it's killed, with subprocess.TimeoutExpired.
    """
    argv = [str(a) for a in args]
    if show:
        print(f"$ {' '.join(argv)}", flush=True)
    environment = {k: v for k, v in {**os.environ, **(env or {})}.items() if v is not None}
    pipe = None if show else subprocess.PIPE
    result = subprocess.run(
        argv,
        input=data,
        stdin=subprocess.DEVNULL if data is None else None,
        stdout=pipe,
        stderr=pipe,
        env=environment,
        check=False,
        timeout=timeout,
    )
    if check and result.returncode != 0:
        output = b"" if show else (result.stderr or b"") + (result.stdout or b"")
        raise Abort(f"{' '.join(argv)} failed ({result.returncode})\n{output.decode(errors='replace').strip()}")
    return result


def output(*args: str | Path, check: bool = True) -> str:
    return run(*args, check=check).stdout.decode(errors="replace").strip()


def load(text: str) -> Any:
    return json.loads(text) if text else {}


def settle() -> None:
    run("udevadm", "settle", "--timeout=30", check=False)


def parse_size(size: str) -> int:
    return int(size[:-1]) * UNITS[size[-1]]


def human(size: int) -> str:
    for unit in ("T", "G", "M"):
        if size >= UNITS[unit]:
            return f"{size / UNITS[unit]:.1f}{unit}"
    return f"{size}B"


def device_size(dev: str) -> int:
    return int(output("blockdev", "--getsize64", dev))


def part_path(disk: str, number: int) -> str:
    return f"{disk}{'p' if disk[-1].isdigit() else ''}{number}"


def probe(dev: str, *where: str) -> dict[str, str]:
    """What blkid finds on the device itself, not in its cache: TYPE, UUID, PTTYPE, ..."""
    result = run("blkid", "-p", "-o", "export", *where, dev, check=False)
    if result.returncode == 8:  # Ambivalent: more than one signature
        return {"TYPE": "several signatures"}
    if result.returncode not in (0, 2):
        raise Abort(f"Can't read {dev}: {result.stderr.decode(errors='replace').strip()}")
    pairs = (line.split("=", 1) for line in result.stdout.decode(errors="replace").splitlines())
    # Without what the partition table says about the device itself (PART_ENTRY_...)
    return {p[0]: p[1] for p in pairs if len(p) == 2 and p[0] in ("TYPE", "PTTYPE", "UUID", "LABEL")}


def is_zero(dev: str) -> bool:
    """Whether the start and end of the device, where anything would have a header, are empty."""
    size = device_size(dev)
    with open(dev, "rb") as f:
        for offset in (0, max(0, size - MIB)):
            f.seek(offset)
            if any(f.read(min(MIB, size))):
                return False
    return True


def zero_ends(dev: str) -> None:
    size = device_size(dev)
    with open(dev, "r+b") as f:
        for offset in (0, max(0, size - MIB)):
            f.seek(offset)
            f.write(bytes(min(MIB, size)))
        f.flush()
        os.fsync(f.fileno())


def describe(found: dict[str, str]) -> str:
    if "TYPE" in found:
        label = f' "{found["LABEL"]}"' if "LABEL" in found else ""
        return f"{found['TYPE']}{label}"
    if "PTTYPE" in found:
        return f"a {found['PTTYPE']} partition table"
    return "unknown data"


def atomic_write(path: Path, data: bytes, mode: int) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=path.parent, prefix=f".{path.name}.")
    with os.fdopen(fd, "wb") as f:
        f.write(data)
        f.flush()
        os.fsync(f.fileno())
    os.chmod(tmp, mode)
    os.rename(tmp, path)


def resolve_in(root: Path, path: str) -> Path:
    """Where that is, with absolute symlinks taken as they are for the system in root"""
    todo = [p for p in path.split("/") if p]
    at = root
    for _ in range(1000):
        if not todo:
            return at
        name = todo.pop(0)
        if name == "..":
            at = at if at == root else at.parent
        elif name != ".":
            step = at / name
            if step.is_symlink():
                target = os.readlink(step)
                at = root if target.startswith("/") else at
                todo = [p for p in target.split("/") if p] + todo
            else:
                at = step
    raise Abort(f"Too many symlinks in {path}")


def efi_variable(name: str, guid: str) -> bytes | None:
    try:
        return (EFIVARS / f"{name}-{guid}").read_bytes()[4:]
    except OSError:
        return None


def pem_to_der(pem: Path) -> bytes:
    return ssl.PEM_cert_to_DER_cert(pem.read_text())


@dataclass
class Options:
    host: str
    flake: str
    root: Path
    disks: dict[str, str]
    erase: set[str]
    passphrase_file: Path | None
    manifest: Path | None
    system: Path | None
    pxe_cert: Path
    check: bool
    yes: bool
    update: bool
    bringup: bool
    no_enroll: bool
    no_system: bool
    restore: str | None
    repo: str | None
    backup_config: Path | None
    move_persist: bool


@dataclass
class Plan:
    steps: dict[str, str] = field(default_factory=dict)
    """What gets made: id -> description"""
    erase: dict[str, str] = field(default_factory=dict)
    """What has to be erased for it: name -> what's there"""
    blocked: list[str] = field(default_factory=list)
    """What has to be solved by hand first"""
    notes: list[str] = field(default_factory=list)
    good: list[str] = field(default_factory=list)


class Installer:
    def __init__(self, opts: Options, manifest: Manifest) -> None:
        self.opts = opts
        self.manifest = manifest
        self.root = opts.root
        self.persist = self.root / "nix/persist/system"
        self.plan = Plan()
        self.applying = False
        self.approved: Plan = Plan()
        self.passphrases: list[bytes] = []
        self.new_passphrase: bytes | None = None
        self.disks: dict[str, str | None] = {}
        self.cleanup: list[tuple[str, Callable[[], object]]] = []
        self.source: Path | None = None
        self.disk_notes: list[str] = []
        self.backup: Backup | None = None
        self.restoring = False
        self.want_bringup = opts.bringup
        # For tests: dies after this many steps, as if the power went out
        self.crash_after = int(os.environ.get("FOXDEN_INSTALL_CRASH_AFTER", "0"))
        self.password_hash: bytes | None = None

    # The plan

    def good(self, text: str) -> None:
        self.plan.good.append(text)

    def note(self, text: str) -> None:
        if text not in self.plan.notes:
            self.plan.notes.append(text)

    def blocked(self, text: str) -> None:
        if self.applying:
            raise Abort(text)
        self.plan.blocked.append(text)

    def step(self, name: str, text: str, action: Callable[[], object] | None) -> bool:
        """Something missing that has to be made. True if it's there now, so only in the second pass."""
        if not self.applying:
            self.plan.steps[name] = text
            return False
        if name not in self.approved.steps:
            raise Abort(f"This wasn't in the plan, so it isn't done: {text}. Run foxden-install again.")
        if action is None:
            raise Abort(f"Can't do this yet: {text}")
        print(f"==> {text}", flush=True)
        action()
        settle()
        # What's done stays done if the power goes out now
        run("sync")
        self.crash_after -= 1
        if self.crash_after == 0:
            os.kill(os.getpid(), signal.SIGKILL)
        return True

    def may_erase(self, name: str, what: str) -> bool:
        """Something else is where one of ours should be. True once it may be erased."""
        if not self.applying:
            self.plan.erase[name] = what
            return False
        if name not in self.approved.erase:
            raise Abort(f"{what}, which wasn't in the plan. Run foxden-install again.")
        return True

    def on_cleanup(self, text: str, action: Callable[[], object]) -> None:
        self.cleanup.append((text, action))

    def close(self, down_to: int = 0) -> None:
        """Closes everything opened, newest first"""
        failed = []
        while len(self.cleanup) > down_to:
            text, action = self.cleanup.pop()
            for attempt in range(5):
                try:
                    action()
                    break
                except Abort as e:
                    # udev and LVM look at devices for a moment after they appear
                    settle()
                    time.sleep(attempt)
                    if attempt == 4:
                        failed.append(f"{text}: {e}")
        if failed:
            raise Abort("Could not close everything:\n" + "\n".join(failed))

    # Disks

    def block_devices(self) -> list[BlockDevice]:
        columns = "PATH,SERIAL,MODEL,SIZE,TYPE,RM,TRAN,MOUNTPOINTS"
        tree = load(output("lsblk", "--json", "--bytes", "--tree", "-o", columns))
        return cast("list[BlockDevice]", tree["blockdevices"])  # lsblk's documented format

    def find_disks(self) -> None:
        devices = [d for d in self.block_devices() if d["type"] == "disk" and not d["path"].startswith("/dev/zram")]
        by_path = {d["path"]: d for d in devices}
        for name, wanted in self.manifest["disks"].items():
            if name in self.opts.disks:
                chosen = self.opts.disks[name]
                if chosen == "none":
                    self.disks[name] = None
                    continue
                path = os.path.realpath(chosen)
                if path not in by_path:
                    raise Abort(f"--disk {name}: {chosen} isn't a disk")
                self.disks[name] = path
                continue
            matches = [d["path"] for d in devices if (d["serial"] or "").strip() == wanted["serial"]]
            if len(matches) > 1:
                raise Abort(f"Several disks have the serial number {wanted['serial']}: {' '.join(matches)}")
            if matches:
                self.disks[name] = matches[0]
        for name in self.opts.disks:
            if name not in self.manifest["disks"]:
                raise Abort(f"--disk {name}: {self.opts.host} has the disks {', '.join(self.manifest['disks'])}")

        def usable(device: BlockDevice) -> bool:
            return device["path"] not in self.disks.values() and not self.mounts(device) and not device["rm"]

        for name, wanted in self.manifest["disks"].items():
            if name in self.disks:
                continue
            print(f"\n{self.opts.host}'s disk {name} (serial number {wanted['serial']}) isn't in this machine.")
            others = [d for d in devices if usable(d)]
            for i, d in enumerate(others, 1):
                found = describe(probe(d["path"])) if probe(d["path"]) else "empty"
                print(f"  {i}) {d['path']}  {human(d['size'])}  {d['model'] or '?'}  {d['serial'] or '?'}  ({found})")
            answer = ""
            if others and not self.opts.yes and not self.opts.check:
                answer = input("Number of the disk that replaces it, or Enter to go on without it: ").strip()
            if answer.isdigit() and 1 <= int(answer) <= len(others):
                self.disks[name] = others[int(answer) - 1]["path"]
            else:
                self.disks[name] = None

        used = [d for d in self.disks.values() if d]
        if len(set(used)) != len(used):
            raise Abort("The same disk can't be two of them")
        for name, disk in self.disks.items():
            if disk is None:
                continue
            serial = (by_path[disk]["serial"] or "").strip()
            wanted_serial = self.manifest["disks"][name]["serial"]
            if serial != wanted_serial:
                self.note(
                    f"{name} is another disk now: in nix/systems/*/{self.opts.host}/, replace the serial number "
                    f"{wanted_serial} with {serial} (disks.nix, and any /dev/disk/by-id path that has it)"
                )
            busy = self.mounts(by_path[disk])
            if busy:
                raise Abort(f"{disk} ({name}) is in use at {', '.join(busy)}. Is this the installer?")

    def mounts(self, device: BlockDevice) -> list[str]:
        found = [m for m in device["mountpoints"] if m]
        for child in device.get("children", []):
            found += self.mounts(child)
        return found

    def replaces(self, name: str) -> str:
        disk = self.disks[name]
        return f"{name} ({disk or 'missing'}, serial number {self.manifest['disks'][name]['serial']})"

    def ensure_partitions(self, name: str) -> dict[int, str]:
        """The device of each partition of the disk that is there"""
        disk = self.disks[name]
        wanted = self.manifest["disks"][name]["partitions"]
        if disk is None or not wanted:
            return {}
        numbers = range(1, len(wanted) + 1)
        found = probe(disk)
        existing: dict[int, dict[str, Any]] = {}
        table = found.get("PTTYPE")
        if table == "gpt" and "TYPE" not in found:
            data = load(output("sfdisk", "--json", disk))["partitiontable"]
            for part in data.get("partitions", []):
                match = re.search(r"(\d+)$", str(part["node"]))
                if match:
                    existing[int(match[1])] = part

        def make(only: Sequence[int], wipe: bool) -> None:
            if wipe:
                for n in existing:
                    if os.path.exists(part_path(disk, n)):
                        run("wipefs", "--all", part_path(disk, n))
                run("wipefs", "--all", disk)
                run("sgdisk", "--zap-all", disk, check=False)
                zero_ends(disk)
            args = []
            for n in only:
                size, kind = wanted[n - 1]["size"], wanted[n - 1]["content"]["type"]
                args += [f"--new={n}:0:{'+' + size if size else '0'}", f"--typecode={n}:{TYPECODES[kind]}"]
                args += [f"--change-name={n}:{LABELS[kind]}"]
            run("sgdisk", *args, disk)
            run("partprobe", disk, check=False)
            settle()
            if wipe:
                for n in only:
                    zero_ends(part_path(disk, n))
            # Otherwise leave what's in there: if only the partition table was lost, that's our data. And
            # if it's anything else, that ends the run, as erasing it wasn't in the plan.
            settle()

        layout = " + ".join(f"{p['size'] or 'rest'} {p['content']['type']}" for p in wanted)
        erase_reason = None
        blank = not found and is_zero(disk)
        lost = {} if found else self.lost_partitions(disk, wanted)
        if lost:
            text = f"make the lost partition table of {disk} again, around the data that is still there: {layout}"
            if not self.step(f"disk:{name}", text, lambda: make(numbers, False)):
                # Looks at the data where the partitions will be
                return {n: self.window(disk, *where) for n, where in lost.items()}
            return {n: part_path(disk, n) for n in numbers}
        if not blank and table != "gpt":
            erase_reason = describe(found)
        elif existing:
            paths = {n: part_path(disk, n) for n in existing}
            states = {n: self.recognize(paths[n], wanted[n - 1]["content"]) for n in existing if n in numbers}
            extra = sorted(set(existing) - set(numbers))
            # Everybody has an ESP, so it says nothing about whose disk this is
            esps = {n for n in states if wanted[n - 1]["content"]["type"] == "esp"}
            empty = all(state == "blank" or (n in esps and state == "ours") for n, state in states.items())
            if extra or not any(state == "ours" for n, state in states.items() if n not in esps):
                sizes_fit = all(self.size_fits(disk, existing, n, wanted[n - 1]["size"]) for n in states)
                if extra or not empty or not sizes_fit:
                    listing = ", ".join(
                        f"{n}: {describe(probe(paths[n])) if not (probe(paths[n]) == {} and is_zero(paths[n])) else 'empty'}"
                        for n in sorted(existing)
                    )
                    erase_reason = f"partitions that aren't this host's ({listing})"

        if erase_reason is not None:
            if self.may_erase(name, f"disk {self.replaces(name)} has {erase_reason}"):
                self.step(f"disk:{name}", f"erase and partition {disk}: {layout}", lambda: make(numbers, True))
                return {n: part_path(disk, n) for n in numbers}
            self.plan.steps[f"disk:{name}"] = f"erase and partition {disk}: {layout}"
            return {}
        missing = [n for n in numbers if n not in existing]
        if missing:
            if len(missing) == len(wanted):
                text = f"partition {disk}: {layout}"
            else:
                text = f"add the missing partition {', '.join(map(str, missing))} to {disk}"
            self.step(f"disk:{name}", text, lambda: make(missing, False))
        for n in numbers:
            if n not in existing or wanted[n - 1]["content"]["type"] != "esp":
                continue
            if str(existing[n]["type"]).upper() != ESP_TYPE:
                text = f"mark {part_path(disk, n)} as an ESP, which the firmware looks for"
                mark = partial(run, "sgdisk", f"--typecode={n}:EF00", disk)
                self.step(f"type:{name}:{n}", text, mark)
        if not missing:
            self.good(f"{disk} ({name}): partitioned")
        return {n: part_path(disk, n) for n in numbers if n in existing or self.applying}

    def lost_partitions(self, disk: str, wanted: list[Part]) -> dict[int, tuple[int, int]]:
        """Where the partitions were, if there's no partition table but at least one of ours is certainly
        there: offsets and sizes, as sgdisk makes them. Empty if not."""
        found: dict[int, tuple[int, int]] = {}
        certain = False
        # The table's backup at the end: 128 entries of 128 bytes, and a sector
        offset, end = MIB, device_size(disk) - 128 * 128 - int(output("blockdev", "--getss", disk))
        for number, part in enumerate(wanted, 1):
            size = parse_size(part["size"]) if part["size"] else end - offset
            if size <= 0 or offset + size > end:
                return {}
            content = part["content"]
            data = probe(disk, "--offset", str(offset), "--size", str(size))
            identity = data.get("UUID", "").replace("-", "")
            if content["type"] == "luks" and data.get("TYPE") == "crypto_LUKS":
                certain |= identity == str(content["uuid"]).replace("-", "")
            elif content["type"] == "raid" and data.get("TYPE") == "linux_raid_member":
                uuid = self.manifest["raids"][str(content["name"])]["uuid"]
                certain |= identity == uuid.replace(":", "")
            elif content["type"] == "zfs" and data.get("TYPE") == "zfs_member":
                certain |= data.get("LABEL") == content["name"]
            found[number] = (offset, size)
            offset += size
        return found if certain else {}

    def window(self, disk: str, offset: int, size: int) -> str:
        """That part of the disk, as a device"""
        loop = output("losetup", "--find", "--show", "--offset", str(offset), "--sizelimit", str(size), disk)
        self.on_cleanup(f"detach {loop}", partial(run, "losetup", "--detach", loop))
        settle()
        return loop

    def size_fits(self, disk: str, existing: dict[int, dict[str, Any]], number: int, size: str | None) -> bool:
        actual = int(existing[number]["size"]) * int(output("blockdev", "--getss", disk))
        if size is not None:
            return abs(actual - parse_size(size)) <= 2 * MIB
        end = (int(existing[number]["start"]) * int(output("blockdev", "--getss", disk))) + actual
        return device_size(disk) - end <= 4 * MIB

    def recognize(self, dev: str, content: Content) -> str:
        """ours, blank or other. Only a look at the header, which doesn't open anything."""
        found = probe(dev)
        kind = content["type"]
        if not found:
            return "blank" if is_zero(dev) else "other"
        expected = {
            "esp": "vfat",
            "luks": "crypto_LUKS",
            "lvm": "LVM2_member",
            "xfs": "xfs",
            "raid": "linux_raid_member",
            "zfs": "zfs_member",
            "swap": "swap",
        }
        if kind == "swap" and found.get("TYPE") == "swsuspend":
            return "ours"
        if found.get("TYPE") != expected[kind]:
            return "other"
        if kind == "raid" and self.raid_uuid(dev) != self.manifest["raids"][str(content["name"])]["uuid"]:
            return "other"
        if kind == "zfs" and found.get("LABEL") != content["name"]:
            return "other"
        return "ours"

    def broken(self, dev: str, key: str, text: str) -> bool:
        """Ours, but unusable. Only an explicit --erase gives up on it. True if it does, to make it anew"""
        if key not in self.opts.erase:
            self.blocked(f"{text}, or pass --erase {key} if there's nothing in it to keep")
            return False
        if self.may_erase(key, f"{dev} can't be used"):
            self.wipe(dev)
        return True

    def wipe(self, dev: str) -> None:
        print(f"==> erase {dev}", flush=True)
        run("wipefs", "--all", dev)
        zero_ends(dev)
        settle()

    def replace(self, dev: str | None, content: Content, key: str) -> bool:
        """Whether there's something of ours on dev already. Otherwise it's for the caller to make it."""
        if dev is None:
            return False
        state = self.recognize(dev, content)
        if state != "other":
            return state == "ours"
        found = probe(dev)
        if self.may_erase(key, f"{dev} should be {key}'s {content['type']}, but has {describe(found)}"):
            self.wipe(dev)
        return False

    # RAID

    def raid_uuid(self, dev: str) -> str | None:
        match = re.search(r"^MD_UUID=(\S+)", output("mdadm", "--examine", "--export", dev, check=False), re.MULTILINE)
        return match[1] if match else None

    def running_raid(self, uuid: str) -> str | None:
        for path in sorted(Path("/sys/block").glob("md*")):
            detail = output("mdadm", "--detail", "--export", f"/dev/{path.name}", check=False)
            if f"MD_UUID={uuid}" in detail.splitlines():
                return f"/dev/{path.name}"
        return None

    def ensure_raid(self, name: str, parts: dict[str, dict[int, str]]) -> None:
        raid = self.manifest["raids"][name]
        content: Content = {"type": "raid", "name": name, "uuid": None, "mount": None, "content": None, "volumes": []}
        ours: list[str] = []
        new: list[str] = []
        count = absent = 0
        planned: list[str] = []
        # Steps are named after these, as a device can be another one, or not there yet, when it's planned
        places: dict[str, str] = {}
        for disk, spec in self.manifest["disks"].items():
            for number, part in enumerate(spec["partitions"], 1):
                if part["content"]["type"] != "raid" or part["content"]["name"] != name:
                    continue
                count += 1
                dev = parts[disk].get(number)
                if dev is None:
                    if self.disks[disk] is None:
                        absent += 1
                        self.note(f"{name} runs without {self.replaces(disk)}")
                    else:
                        planned.append(f"{disk}:{number}")
                    continue
                places[dev] = f"{disk}:{number}"
                if self.replace(dev, content, places[dev]):
                    ours.append(dev)
                else:
                    new.append(dev)
        if absent == count:
            self.blocked(f"{name}: none of its disks are here")
            return

        if not ours:
            array = f"/dev/{name}"

            def create() -> None:
                disks = new + ["missing"] * absent
                if os.path.exists(f"/sys/block/{name}"):
                    raise Abort(f"{array} is another array. Stop it first: mdadm --stop {array}")
                args = ["--level=1", f"--raid-devices={count}", "--metadata=1.2", f"--uuid={raid['uuid']}"]
                args += ["--bitmap=internal", "--homehost=any", f"--name={name}", "--run"]
                run("mdadm", "--create", array, *args, *disks, data=b"y\n")
                self.on_cleanup(f"stop {array}", partial(run, "mdadm", "--stop", array))
                settle()
                zero_ends(array)

            made = self.step(f"raid:{name}", f"create the RAID1 {name}", create)
            self.ensure(array if made else None, raid["content"])
            return

        dev = f"/dev/{name}"
        members: dict[str, str] = {}
        running = self.running_raid(raid["uuid"])
        if running:
            dev = running
            if self.applying:
                run("mdadm", "--readwrite", dev, check=False)
        else:
            if os.path.exists(f"/sys/block/{name}"):
                dev = "/dev/md/foxden-" + name
            mode = [] if self.applying else ["--readonly"]
            members = {m if self.applying else self.overlay(m): m for m in ours}
            try:
                run("mdadm", "--assemble", "--run", *mode, f"--uuid={raid['uuid']}", dev, *members)
            except Abort as error:
                raise Abort(
                    f"{name} doesn't start from {' and '.join(ours)}. That's what happens if the disk with the only complete"
                    f" copy is gone, as when it was still being copied from: put that disk back. If the data may go,"
                    f" make {name} from zero: mdadm --zero-superblock {' '.join(ours)}, and run this again.\n{error}"
                ) from None
            dev = os.path.realpath(dev)
            self.on_cleanup(f"stop {dev}", partial(run, "mdadm", "--stop", dev))
            settle()
        kernel_name = os.path.basename(dev)
        active = {f"/dev/{p.name.removeprefix('dev-')}" for p in Path(f"/sys/block/{kernel_name}/md").glob("dev-*")}
        active = {members.get(m, m) for m in active}
        stale = [m for m in ours if m not in active]
        for member in new + stale:
            again = " again" if member in stale else ""

            def add(member: str = member) -> None:
                run("mdadm", "--manage", dev, "--add", member)

            self.step(f"raid:{name}:{places[member]}", f"add {member} to {name}{again}, which syncs in the background", add)
        for place in [] if self.applying else planned:
            self.plan.steps[f"raid:{name}:{place}"] = f"add the new partition to {name}, which syncs in the background"
        if not new and not stale and not planned and not absent:
            self.good(f"{name}: assembled")
        self.ensure(dev, raid["content"])

    def overlay(self, dev: str) -> str:
        """The device, with all writes only going to memory. Even with --readonly and read-only
        disks, Linux writes an array's bitmap when it's assembled and stopped."""
        name = f"foxden-look-{os.path.basename(dev)}"
        WORK.mkdir(mode=0o700, parents=True, exist_ok=True)
        cow = WORK / f"{name}.cow"
        with cow.open("wb") as f:
            f.truncate(64 * MIB)
        self.on_cleanup(f"delete {cow}", cow.unlink)
        loop = output("losetup", "--find", "--show", cow)
        self.on_cleanup(f"detach {loop}", partial(run, "losetup", "--detach", loop))
        table = f"0 {output('blockdev', '--getsz', dev)} snapshot {dev} {loop} N 8"
        run("dmsetup", "create", name, "--noudevrules", "--table", table)
        self.on_cleanup(f"remove {name}", partial(run, "dmsetup", "remove", "--retry", name))
        # Without udev's rules, there's no link in /dev/mapper
        return "/dev/" + output("dmsetup", "info", "--columns", "--noheadings", "-o", "blkdevname", name)

    # What's on a partition, array, or volume

    def ensure(self, dev: str | None, content: Content, key: str | None = None) -> None:
        kind = content["type"]
        handlers = {"esp": self.ensure_esp, "luks": self.ensure_luks, "lvm": self.ensure_lvm}
        handlers |= {"xfs": self.ensure_xfs, "swap": self.ensure_swap}
        if kind in handlers:
            handlers[kind](dev, content, key or content["name"] or content["mount"] or kind)

    def mount(self, dev: str, target: str, *options: str) -> bool:
        path = self.root / target.lstrip("/")
        path.mkdir(parents=True, exist_ok=True)
        args = ["-o", ",".join(options)] if options else []
        if run("mount", *args, dev, path, check=False).returncode != 0:
            return False
        self.on_cleanup(f"unmount {path}", lambda: run("umount", path))
        return True

    def ensure_esp(self, dev: str | None, content: Content, key: str) -> None:
        mount, uuid = str(content["mount"]), content["uuid"]
        exists = self.replace(dev, content, key)
        if exists and dev and not self.mount(dev, mount, *([] if self.applying else ["ro"])):
            if not self.broken(dev, key, f"{dev} ({mount}) doesn't mount. Check it with fsck.vfat"):
                return
            exists = False
        if not exists:

            def make() -> None:
                volume = ["-i", uuid.replace("-", "")] if uuid else []
                run("mkfs.vfat", "-F", "32", "-n", "ESP", *volume, str(dev))
                settle()
                if not self.mount(str(dev), mount):
                    raise Abort(f"The new file system on {dev} doesn't mount")

            self.step(f"esp:{mount}", f"format {dev or 'the new ESP'} for {mount}", make)
            return
        if uuid and dev and probe(dev).get("UUID") != uuid:
            actual = probe(dev).get("UUID")
            text = f"change the volume ID of {dev} from {actual} to {uuid}, which the config mounts as {mount}"

            def rename() -> None:
                _, unmount = self.cleanup.pop()
                unmount()
                run("fatlabel", "-i", dev, uuid.replace("-", ""))
                self.mount(dev, mount)

            self.step(f"esp:{mount}", text, rename)
        self.good(f"{dev}: ESP for {mount}")

    def ask_passphrase(self, prompt: str) -> bytes | None:
        if self.opts.yes or self.opts.passphrase_file:
            return None
        return getpass.getpass(prompt).encode() or None

    def get_new_passphrase(self, name: str) -> bytes:
        if self.new_passphrase is not None:
            return self.new_passphrase
        if self.passphrases:
            self.new_passphrase = self.passphrases[0]
            print(f"{name} gets the same passphrase as this machine's other disks")
            return self.new_passphrase
        while True:
            first = self.ask_passphrase(f"New passphrase for {name}: ")
            if first is None:
                raise Abort("Without a passphrase there is no encrypted disk")
            if self.ask_passphrase("Once more: ") == first:
                self.new_passphrase = first
                self.passphrases.insert(0, first)
                return first
            print("Those weren't the same")

    def ensure_luks(self, dev: str | None, content: Content, key: str) -> None:
        name, uuid, inner = str(content["name"]), content["uuid"], content["content"]
        assert inner is not None
        mapped = f"/dev/mapper/{name}"
        exists = self.replace(dev, content, key)
        if exists and dev:
            header = load(output("cryptsetup", "luksDump", "--dump-json-metadata", dev, check=False) or "{}")
            if header and not header.get("keyslots"):
                # What's left of an interrupted luksFormat: nothing can open it
                if self.may_erase(key, f"{dev} has a LUKS header without any key"):
                    self.wipe(dev)
                exists = False
            elif self.applying and key in self.approved.erase:
                self.wipe(dev)
                exists = False
            elif not self.unlock(dev, name):
                if not self.broken(dev, key, f"{name} ({dev}) stays locked, so it can't be checked. Find its passphrase"):
                    return
                exists = False
        if not exists:

            def make() -> None:
                passphrase = self.get_new_passphrase(name)
                args = ["--type", "luks2", "--batch-mode", "--key-file=-"]
                if uuid:
                    args.append(f"--uuid={uuid}")
                run("cryptsetup", "luksFormat", *args, str(dev), data=passphrase)
                settle()
                self.open_luks(str(dev), name, passphrase)
                zero_ends(mapped)

            made = self.step(f"luks:{name}", f"encrypt {dev or 'the new device'} as {name}", make)
            self.ensure(mapped if made else None, inner)
            return
        assert dev is not None
        actual = output("cryptsetup", "luksUUID", dev)
        if uuid and actual != uuid:
            text = f"change the UUID of {dev} from {actual} to {uuid}, by which the config unlocks {name}"
            self.step(
                f"uuid:{name}", text, lambda: run("cryptsetup", "luksUUID", "--batch-mode", f"--uuid={uuid}", dev)
            )
        self.good(f"{dev}: LUKS, unlocked as {name}")
        self.ensure(mapped, inner)

    def open_luks(self, dev: str, name: str, passphrase: bytes) -> bool:
        mode = ["--allow-discards"] if self.applying else ["--readonly"]
        result = run("cryptsetup", "open", "--key-file=-", *mode, dev, name, data=passphrase, check=False)
        if result.returncode == 2:  # Wrong passphrase
            return False
        if result.returncode != 0:
            raise Abort(f"Can't open {dev}: {result.stderr.decode(errors='replace').strip()}")
        self.on_cleanup(f"close {name}", lambda: run("cryptsetup", "close", name))
        settle()
        return True

    def unlock(self, dev: str, name: str) -> bool:
        if os.path.exists(f"/dev/mapper/{name}"):
            raise Abort(f"/dev/mapper/{name} is open already. Close it first: cryptsetup close {name}")
        for known in self.passphrases:
            if self.open_luks(dev, name, known):
                return True
        for _ in range(3):
            passphrase = self.ask_passphrase(f"Passphrase of {name} ({dev}), or Enter to skip it: ")
            if passphrase is None:
                return False
            if self.open_luks(dev, name, passphrase):
                self.passphrases.append(passphrase)
                return True
            print("That's not it")
        return False

    def ensure_lvm(self, dev: str | None, content: Content, key: str) -> None:
        group = str(content["name"])
        exists = self.replace(dev, content, key)
        if not exists:

            def make() -> None:
                run("pvcreate", "--yes", str(dev))
                run("vgcreate", group, str(dev))

            if not self.step(f"lvm:{group}", f"create the volume group {group}", make):
                for volume in content["volumes"]:
                    self.step(f"lv:{volume['name']}", self.volume_text(group, volume), None)
                    self.ensure(None, volume["content"], f"{group}/{volume['name']}")
                return
        assert dev is not None
        report = load(output("pvs", "--reportformat", "json", "-o", "vg_name", dev))
        actual = str(report["report"][0]["pv"][0]["vg_name"])
        if not actual:
            text = f"create the volume group {group} on the empty physical volume {dev}"
            if not self.step(f"lvm:{group}", text, lambda: run("vgcreate", group, dev)):
                for volume in content["volumes"]:
                    self.step(f"lv:{volume['name']}", self.volume_text(group, volume), None)
                    self.ensure(None, volume["content"], f"{group}/{volume['name']}")
                return
        elif actual != group:
            self.blocked(f"{dev} has the volume group {actual}, not {group}. Rename it: vgrename {actual} {group}")
            return
        # Read-only while looking, which doesn't write to LVM's metadata either
        config = [] if self.applying else ["--config", f'activation{{read_only_volume_list=["{group}"]}}']
        run("vgchange", "--activate", "n", group, check=False)
        run("vgchange", "--activate", "y", *config, group)
        self.on_cleanup(f"deactivate {group}", lambda: run("vgchange", "--activate", "n", group))
        settle()
        volumes = load(output("lvs", "--reportformat", "json", "-o", "lv_name", group))["report"][0]["lv"]
        names = {str(v["lv_name"]) for v in volumes}
        for volume in content["volumes"]:
            name = str(volume["name"])
            path: str | None = f"/dev/{group}/{name}"
            if name not in names:
                units = ["--reportformat", "json", "--units", "b", "--nosuffix", "-o", "vg_free"]
                free = int(load(output("vgs", *units, group))["report"][0]["vg"][0]["vg_free"])
                if free < (parse_size(volume["size"]) if volume["size"] else 16 * UNITS["G"]):
                    self.blocked(f"{group} has no volume {name}, and only {human(free)} left to make it")
                    continue

                def create(volume: Part = volume, name: str = name) -> None:
                    size = ["-L", volume["size"]] if volume["size"] else ["-l", "100%FREE"]
                    run("lvcreate", "--yes", "--wipesignatures", "y", *size, "-n", name, group)
                    settle()
                    zero_ends(f"/dev/{group}/{name}")

                if not self.step(f"lv:{name}", self.volume_text(group, volume), create):
                    path = None
            else:
                self.good(f"{path}: there")
            self.ensure(path, volume["content"], f"{group}/{name}")

    def volume_text(self, group: str, volume: Part) -> str:
        return f"create the logical volume {group}/{volume['name']} ({volume['size'] or 'rest'})"

    def ensure_swap(self, dev: str | None, content: Content, key: str) -> None:
        exists = self.replace(dev, content, key)
        if exists and dev:
            if probe(dev).get("TYPE") == "swsuspend":
                self.blocked(
                    f"{dev} holds a hibernated system: changing its file systems now would corrupt them when it "
                    "resumes. Boot it and shut it down first"
                )
                return
            self.good(f"{dev}: swap")
            return
        self.step(f"swap:{key}", f"make swap on {dev or key}", lambda: run("mkswap", str(dev)))

    def ensure_xfs(self, dev: str | None, content: Content, key: str) -> None:
        mount = str(content["mount"])
        # norecovery: the log would be replayed even when mounting read-only
        options = [] if self.applying else ["ro", "norecovery"]
        if self.replace(dev, content, key) and dev:
            if self.mount(dev, mount, *options):
                self.good(f"{dev}: XFS for {mount}")
                return
            if not self.broken(dev, key, f"{dev} ({mount}) has an XFS file system that doesn't mount. Try xfs_repair"):
                return

        def make() -> None:
            run("mkfs.xfs", str(dev))
            settle()
            if not self.mount(str(dev), mount):
                raise Abort(f"The new file system on {dev} doesn't mount")

        self.step(f"xfs:{mount}", f"format {dev or key} as XFS for {mount}", make)

    # ZFS

    def importable(self) -> dict[str, str]:
        text = output("zpool", "import", "-d", "/dev/disk/by-path", "-d", "/dev", check=False)
        pools = re.findall(r"^\s*pool: (\S+)$.*?^\s*state: (\S+)$", text, re.MULTILINE | re.DOTALL)
        return {str(name): str(state) for name, state in pools}

    def ensure_pool(self, name: str, parts: dict[str, dict[int, str]]) -> None:
        pool = self.manifest["pools"][name]
        if name in output("zpool", "list", "-H", "-o", "name", check=False).split():
            raise Abort(f"The pool {name} is imported already. Export it first: zpool export {name}")
        state = self.importable().get(name)
        if state is not None:
            self.check_pool(name, pool, state)
            return

        vdevs: list[str] = []
        planned = False
        for vdev in pool["vdevs"]:
            vdevs += [vdev["class"]] if vdev["class"] else []
            vdevs.append(vdev["type"])
            for member in vdev["members"]:
                disk, _, number = member.partition(":")
                if self.disks[disk] is None:
                    self.blocked(f"The pool {name} can't be created without {self.replaces(disk)}")
                    return
                dev = parts[disk].get(int(number)) if number else self.disks[disk]
                if dev is None:
                    planned = True
                    continue
                found = probe(dev)
                if found.get("TYPE") == "zfs_member" or found.get("PTTYPE") == "gpt":
                    # ZFS partitions whole disks itself, so look for the pool on their first partition
                    first = part_path(dev, 1)
                    inner = probe(first) if found.get("PTTYPE") == "gpt" and os.path.exists(first) else found
                    if inner.get("TYPE") == "zfs_member" and inner.get("LABEL") == name:
                        self.blocked(
                            f"{dev} belongs to the pool {name}, but the pool can't be imported. See what "
                            f"zpool import says: this is never erased from here"
                        )
                        return
                    if inner.get("TYPE") == "zfs_member":
                        found = inner
                if (found or not is_zero(dev)) and self.may_erase(
                    member, f"{dev} should be a new disk of the pool {name}, but has {describe(found)}"
                ):
                    run("wipefs", "--all", dev)
                    run("sgdisk", "--zap-all", dev, check=False)
                    zero_ends(dev)
                    settle()
                vdevs.append(dev)

        text = f"create the pool {name} with {len(pool['datasets'])} datasets"
        key = self.decrypt(pool["keyFile"], binary=True)
        if key is None:
            if "system" in self.plan.steps and not self.applying:
                # The host's key gets into sops before the system is installed, or it doesn't
                self.plan.steps[f"pool:{name}"] = f"{text}, if its key can be read by then"
                return
            for disk_name in [m for vdev in pool["vdevs"] for m in vdev["members"]]:
                self.plan.erase.pop(disk_name, None)
            self.note(
                f"The pool {name} doesn't exist yet. Its key, secrets/{pool['keyFile']}, needs the host key in "
                "sops first: run foxden-install once more then"
            )
            return
        if planned and self.applying:
            raise Abort(f"Not all of {name}'s partitions are there")

        def create() -> None:
            location = self.key_location(pool, key)
            options = [a for k, v in pool["options"].items() for a in ("-o", f"{k}={v}")]
            properties = [a for k, v in pool["properties"].items() for a in ("-O", f"{k}={v}")]
            # -f: mirrors and raidz in one pool
            run("zpool", "create", "-f", *options, *properties, "-R", self.root / "pools", name, *vdevs)
            self.on_cleanup(f"export {name}", lambda: run("zpool", "export", name))
            encryption = {"encryption": "aes-256-gcm", "keyformat": "raw", "keylocation": location}
            settings = {**encryption, "mountpoint": "legacy", **pool["rootProperties"]}
            run("zfs", "create", *[a for k, v in settings.items() for a in ("-o", f"{k}={v}")], pool["root"])
            for dataset in pool["datasets"]:
                if dataset != pool["root"]:
                    run("zfs", "create", "-p", dataset)

        self.step(f"pool:{name}", text, create)

    def key_location(self, pool: Pool, key: bytes) -> str:
        path = Path("/run/secrets") / pool["keyFile"]
        atomic_write(path, key, 0o400)
        self.on_cleanup(f"remove {path}", lambda: path.unlink(missing_ok=True))
        return f"file://{path}"

    def check_pool(self, name: str, pool: Pool, state: str) -> None:
        if state != "ONLINE":
            self.note(f"The pool {name} is {state}. See zpool status once the system runs: this isn't repaired here")
            if state not in ("DEGRADED",):
                return
        # -f: the pool was last used by the installed system. Read-only, that can't do any harm
        run("zpool", "import", "-o", "readonly=on", "-f", "-N", "-R", self.root / "pools", "-d", "/dev", name)
        self.on_cleanup(f"export {name}", lambda: run("zpool", "export", name))
        there = output("zfs", "list", "-H", "-r", "-o", "name", name).splitlines()
        missing = [d for d in pool["datasets"] if d not in there]
        if not missing:
            self.good(f"{name}: {state}, with all {len(pool['datasets'])} datasets")
            return
        key = self.decrypt(pool["keyFile"], binary=True)
        if key is None:
            self.note(f"{name} misses the datasets {', '.join(missing)}, which need its key from sops")
            return

        def create() -> None:
            text, export = self.cleanup.pop()
            export()
            run("zpool", "import", "-N", "-R", self.root / "pools", "-d", "/dev", name)
            self.on_cleanup(text, export)
            location = self.key_location(pool, key)
            if pool["root"] in there:
                run("zfs", "load-key", "-L", location, pool["root"])
            else:
                raise Abort(f"{name} has no {pool['root']}")
            for dataset in missing:
                run("zfs", "create", "-p", dataset)

        self.step(f"datasets:{name}", f"create the datasets {', '.join(missing)}", create)

    # Backups (backupmgr, which is restic with its config in the host's secrets)

    def backup_config(self) -> dict[str, Any]:
        if self.opts.backup_config:
            return cast("dict[str, Any]", json.loads(self.opts.backup_config.read_text()))
        name = f"{self.opts.host}.yaml"
        data = self.decrypt(name, extract="backupmgr")
        while data is None and not self.opts.yes:
            print(f"\nThe backups' passwords are in secrets/{name}, which this machine can't read (yet).")
            key = getpass.getpass("Your own age key for sops (AGE-SECRET-KEY-..., only kept in memory): ").strip()
            if not key:
                break
            os.environ["SOPS_AGE_KEY"] = key
            data = self.decrypt(name, extract="backupmgr")
        if data is None:
            raise Abort(f"Can't read the backupmgr secret in secrets/{name}: set SOPS_AGE_KEY, or pass --backup-config")
        return cast("dict[str, Any]", json.loads(data))

    def find_backup(self) -> Backup:
        """The snapshot to restore: the newest of all repositories, or of the one from --repo"""
        config = self.backup_config()
        repos: dict[str, dict[str, str]] = config["repos"]
        if self.opts.repo and self.opts.repo not in repos:
            raise Abort(f"--repo {self.opts.repo}: there are {', '.join(repos)}")
        found: list[Backup] = []
        problems = []
        for name, repo in repos.items():
            if self.opts.repo not in (None, name):
                continue
            environment: dict[str, str | None] = {
                "RESTIC_PASSWORD": repo["password"],
                "RESTIC_REPOSITORY": repo["uri"],
                **dict(str(e).split("=", 1) for e in config.get("environment") or []),
            }
            args = [str(a) for a in (config.get("args") or {}).get("default") or []]
            # Never writes to the repository, not even a lock
            args.append("--no-lock")
            backup = Backup(name, environment, args, repo["uri"], {"id": "", "time": "", "paths": []}, 0)
            print(f"Looking for backups in {name}", flush=True)
            with self.repository(backup) as problem:
                if problem is None:
                    problem = self.find_snapshot(backup)
            if problem is None:
                found.append(backup)
            else:
                problems.append(f"{name}: {problem}")
        # Of equally new ones, the first in the config
        for backup in sorted(found, key=lambda b: datetime.fromisoformat(b.snapshot["time"]), reverse=True):
            with self.repository(backup) as problem:
                if problem is None and not self.in_snapshot(backup, "/nix/persist"):
                    problem = f"the snapshot {backup.snapshot['id'][:8]} doesn't have /nix/persist"
            if problem is None:
                for text in problems:
                    self.note(f"There may be a newer backup in a repository that can't be used. {text}")
                return backup
            problems.append(f"{backup.repo}: {problem}")
        raise Abort("Found no backup to restore:\n  " + "\n  ".join(problems))

    def find_snapshot(self, backup: Backup) -> str | None:
        """Fills in the repository's newest snapshot, or returns what's wrong"""
        flags = ["--no-cache", *backup.args]
        command = ["restic", "snapshots", "--json", "--host", self.opts.host, *flags]
        # restic retries for a quarter of an hour if a server is gone, and there are others to look at
        timeout = None if self.opts.repo else LIST_TIMEOUT
        try:
            result = run(*command, check=False, env=backup.environment, timeout=timeout)
        except subprocess.TimeoutExpired:
            return f"no answer within {LIST_TIMEOUT} seconds (--repo {backup.repo} waits for longer)"
        if result.returncode != 0:
            error = result.stderr.decode(errors="replace").strip().splitlines()
            return error[-1] if error else "restic failed"
        wanted = self.opts.restore or "latest"
        found = [
            snapshot
            for snapshot in load(result.stdout.decode()) or []
            if any(self.related(str(path), "/nix/persist") for path in snapshot["paths"])
            and (wanted == "latest" or str(snapshot["id"]).startswith(wanted))
        ]
        if not found:
            return f"no snapshot of {self.opts.host}'s /nix/persist ({wanted})"
        newest = max(found, key=lambda snapshot: datetime.fromisoformat(str(snapshot["time"])))
        backup.snapshot = {"id": str(newest["id"]), "time": str(newest["time"]), "paths": newest["paths"]}
        backup.size = int((newest.get("summary") or {}).get("total_bytes_processed") or 0)
        return None

    def in_snapshot(self, backup: Backup, path: str) -> bool:
        if not any(self.related(p, path) for p in backup.snapshot["paths"]):
            return False
        command = ["restic", "ls", "--json", "--no-cache", *backup.args, backup.snapshot["id"], path]
        listing = run(*command, check=False, env=backup.environment)
        entries = [load(line) for line in listing.stdout.decode(errors="replace").splitlines()]
        return any(str(entry.get("path", "")).startswith(f"{path}/") for entry in entries)

    @contextlib.contextmanager
    def repository(self, backup: Backup) -> Iterator[str | None]:
        """With the repository there, if it's on one of the host's own pools. Gives what's wrong with it"""
        mark = len(self.cleanup)
        try:
            yield self.open_local_repo(backup.uri) if backup.uri.startswith("/") else None
        finally:
            self.close(mark)

    @staticmethod
    def related(path: str, other: str) -> bool:
        """Whether one is the other, or in it"""
        a, b = Path(path), Path(other)
        return a.is_relative_to(b) or b.is_relative_to(a)

    def open_local_repo(self, uri: str) -> str | None:
        """Mounts the pool a repository is on, read-only, where the config expects it. Returns what's wrong"""
        if (Path(uri) / "config").exists():
            return None
        mounts = self.manifest["datasetMounts"]
        dataset = next((d for d, m in sorted(mounts.items(), key=lambda i: -len(i[1])) if uri.startswith(m)), None)
        if dataset is None:
            return f"{uri} isn't here"
        name = dataset.split("/")[0]
        pool = self.manifest["pools"][name]
        key = self.decrypt(pool["keyFile"], binary=True)
        if key is None:
            return f"the key of the pool {name} can't be read"
        if name not in self.importable():
            return f"the pool {name} isn't here"
        # Without -R, as the repository's path is that on the host. -N, so nothing gets mounted by itself
        run("zpool", "import", "-o", "readonly=on", "-o", "cachefile=none", "-f", "-N", "-d", "/dev", name)
        self.on_cleanup(f"export {name}", lambda: run("zpool", "export", name))
        run("zfs", "load-key", "-L", self.key_location(pool, key), pool["root"])
        target = Path(mounts[dataset])
        target.mkdir(parents=True, exist_ok=True)
        run("mount", "-t", "zfs", "-o", "ro", dataset, target)
        self.on_cleanup(f"unmount {target}", lambda: run("umount", target))
        return None if (Path(uri) / "config").exists() else f"{uri} has no repository"

    def restic_restore(self, backup: Backup, source: str, staging: Path) -> None:
        """Goes on where an interrupted one stopped"""
        staging.mkdir(parents=True, exist_ok=True)
        cache = self.root / "nix/.foxden-restore-cache"
        cache.mkdir(exist_ok=True)
        environment = backup.environment | {"RESTIC_CACHE_DIR": str(cache)}
        what = f"{backup.snapshot['id']}:{source}"
        # By content: after a power cut, a file's size and time don't say that its data was written
        # And without what an interrupted restore of an older snapshot left
        flags = ["--target", str(staging), "--overwrite", "always", "--delete", *backup.args]
        with self.repository(backup) as problem:
            if problem:
                raise Abort(f"{backup.repo}: {problem}")
            run("restic", "restore", what, *flags, show=True, env=environment)
        run("sync")
        shutil.rmtree(cache)

    def ensure_restored(self) -> None:
        nix = self.root / "nix"
        persist, staging, done = nix / "persist", nix / "persist.restoring", nix / ".foxden-restored"
        exists = os.path.ismount(nix) and persist.exists()
        if self.opts.restore is None:
            if os.path.ismount(nix) and staging.exists():
                self.blocked("Restoring this machine from its backup was interrupted. Pass --restore to go on")
            elif not exists and self.manifest["backups"]:
                self.note(f"This starts from zero. {self.opts.host} has backups: --restore brings its data back instead")
            return
        if exists and not self.opts.move_persist:
            if done.exists():
                self.good(f"Restored from {done.read_text().strip()}")
                self.restore_others()
                return
            self.blocked(
                "There's data in /nix/persist already, and restoring never replaces that. With --move-persist it "
                "gets moved to /nix/persist.old-<time> first"
            )
            return
        if self.backup is None:
            self.backup = self.find_backup()
        backup = self.backup
        if exists and done.exists() and done.read_text().strip() == str(backup):
            self.good(f"Restored from {backup}")
            self.restore_others()
            return
        if os.path.ismount(nix) and backup.size > shutil.disk_usage(nix).total:
            self.blocked(f"The backup {backup} doesn't fit on /nix")
            return
        if exists:
            old = nix / f"persist.old-{time.strftime('%Y%m%d-%H%M%S')}"
            self.step("persist", f"move /nix/persist away, to {old.name}", lambda: os.rename(persist, old))

        def restore() -> None:
            self.restic_restore(backup, "/nix/persist", staging)
            # Then all at once: /nix/persist is either all of the backup, or not there
            atomic_write(done, f"{backup}\n".encode(), 0o644)
            os.rename(staging, persist)
            run("sync")

        self.restoring = not self.step("restore", f"restore /nix/persist from the backup {backup}", restore)
        self.restore_others()

    def restore_others(self) -> None:
        """What else is in the snapshot, like bengalfox's /mnt/zssd, where there's nothing yet"""
        mounts = [str(c["mount"]) for c in self.contents() if c["type"] == "xfs" and c["mount"] != "/nix"]
        for mount in mounts:
            target = self.root / mount.lstrip("/")
            staging, moving = target / ".foxden-restoring", target / ".foxden-moving"
            mounted = os.path.ismount(target)
            names = {p.name for p in target.iterdir()} if mounted else set()
            if names and not names & {staging.name, moving.name}:
                self.good(f"{mount}: has data, which is kept")
                continue
            if self.backup is None:
                self.backup = self.find_backup()
            backup = self.backup
            with self.repository(backup) as problem:
                if problem or not self.in_snapshot(backup, mount):
                    self.note(f"The backup has nothing of {mount}")
                    continue

            def restore(
                backup: Backup = backup,
                mount: str = mount,
                target: Path = target,
                staging: Path = staging,
                moving: Path = moving,
            ) -> None:
                if not moving.exists():
                    self.restic_restore(backup, mount, staging)
                    moving.touch()
                    run("sync")
                for path in sorted(staging.iterdir()):
                    os.rename(path, target / path.name)
                run("sync")
                staging.rmdir()
                moving.unlink()

            self.step(f"restore:{mount}", f"restore {mount} from the backup", restore)

    def contents(self) -> list[Content]:
        found: list[Content] = []
        todo = [part["content"] for disk in self.manifest["disks"].values() for part in disk["partitions"]]
        todo += [raid["content"] for raid in self.manifest["raids"].values()]
        while todo:
            content = todo.pop(0)
            found.append(content)
            todo += [volume["content"] for volume in content["volumes"]]
            if content["content"]:
                todo.append(content["content"])
        return found

    # Keys

    def ensure_host_keys(self) -> None:
        mounted = os.path.ismount(self.root / "nix")
        for key in self.manifest["hostKeys"]:
            private = self.persist / key["path"].lstrip("/")
            public = private.with_name(private.name + ".pub")
            name = f"ssh:{key['type']}"
            if mounted and private.exists() and private.stat().st_size > 0:
                derived = run("ssh-keygen", "-y", "-P", "", "-f", private, check=False)
                if derived.returncode != 0:
                    self.blocked(f"The SSH host key {private} can't be read. Restore it, or move it away for a new one")
                elif not public.exists() or public.read_bytes().split()[:2] != derived.stdout.split()[:2]:
                    self.step(
                        name,
                        f"write {public.name}, the public half of its key",
                        partial(atomic_write, public, derived.stdout, 0o644),
                    )
                else:
                    self.good(f"SSH host key ({key['type']})")
                continue

            def generate(key: HostKey = key, private: Path = private, public: Path = public) -> None:
                private.parent.mkdir(parents=True, exist_ok=True)
                with tempfile.TemporaryDirectory(dir=private.parent) as tmp:
                    new = Path(tmp) / "key"
                    bits = ["-b", str(key["bits"])] if key["bits"] else []
                    comment = f"root@{self.opts.host}"
                    run("ssh-keygen", "-q", "-t", key["type"], *bits, "-N", "", "-C", comment, "-f", new)
                    # Before the renames, which could otherwise be on the disk before the files' content
                    run("sync")
                    os.rename(new.with_name("key.pub"), public)
                    os.rename(new, private)

            self.step(name, f"generate the SSH host key {private.name}{self.unless_restored()}", generate)

    def unless_restored(self) -> str:
        return ", if the backup doesn't have it" if self.restoring else ""

    def secure_boot_dir(self) -> Path:
        return self.persist / "etc/secureboot"

    def ensure_secure_boot_keys(self) -> None:
        if not self.manifest["secureBoot"]:
            return
        base = self.secure_boot_dir()
        mounted = os.path.ismount(self.root / "nix")
        db = [base / "keys/db/db.key", base / "keys/db/db.pem"]
        there = [mounted and f.exists() and f.stat().st_size > 0 for f in db]
        if all(there):
            same = output("openssl", "pkey", "-in", db[0], "-pubout", check=False) == output(
                "openssl", "x509", "-in", db[1], "-noout", "-pubkey", check=False
            )
            if same:
                self.good("Secure Boot signing key")
            else:
                self.blocked(f"{db[0]} and {db[1]} don't belong together")
            return
        if any(there):
            lost = db[there.index(False)]
            self.blocked(f"The Secure Boot signing key is only half there: {lost} is missing. Restore it")
            return

        def create() -> None:
            self.create_secure_boot_keys(["PK", "KEK", "db"])

        self.step("secureboot", f"generate Secure Boot keys (PK, KEK, db){self.unless_restored()}", create)

    def sbctl_config(self, base: Path) -> Path:
        keys = {
            name.lower() if name != "db" else "db": {
                "privkey": str(base / f"keys/{name}/{name}.key"),
                "pubkey": str(base / f"keys/{name}/{name}.pem"),
                "type": "file",
            }
            for name in ("PK", "KEK", "db")
        }
        config = {
            "landlock": False,
            "keydir": str(base / "keys"),
            "guid": str(base / "GUID"),
            "files_db": str(base / "files.json"),
            "bundles_db": str(base / "bundles.json"),
            "keys": keys,
        }
        path = base / "sbctl.conf"
        path.write_text(json.dumps(config))  # JSON is YAML
        return path

    @contextlib.contextmanager
    def secure_boot_work(self) -> Iterator[Path]:
        """Keys in the making, in memory"""
        WORK.mkdir(mode=0o700, parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(dir=WORK) as tmp:
            yield Path(tmp)

    def create_secure_boot_keys(self, names: Sequence[str]) -> None:
        """Only puts those there that are missing"""
        target = self.secure_boot_dir()
        with self.secure_boot_work() as work:
            run("sbctl", "--disable-landlock", "--config", self.sbctl_config(work), "create-keys")
            target.mkdir(parents=True, exist_ok=True)
            target.chmod(0o750)
            # A new set goes in all at once, so that a power cut never leaves half of one
            keys, new = target / "keys", target / ".keys.new"
            whole = not keys.exists()
            if whole:
                shutil.rmtree(new, ignore_errors=True)
            for name in names:
                for suffix, mode in ((".key", 0o600), (".pem", 0o644)):
                    path = (new if whole else keys) / f"{name}/{name}{suffix}"
                    if path.exists():
                        raise Abort(f"{path} is there already")
                    atomic_write(path, (work / f"keys/{name}/{name}{suffix}").read_bytes(), mode)
            if not (target / "GUID").exists():
                atomic_write(target / "GUID", (work / "GUID").read_bytes(), 0o644)
            if whole:
                run("sync")
                os.rename(new, keys)

    def ensure_enrolled(self) -> None:
        """Whether the firmware has our keys. Enrolling them only works in its Setup Mode."""
        if not self.manifest["secureBoot"]:
            return
        setup = efi_variable("SetupMode", GLOBAL_GUID)
        if setup is None:
            self.note("This isn't booted with UEFI, or the firmware has no Secure Boot: can't check its keys")
            return
        cert = self.secure_boot_dir() / "keys/db/db.pem"
        pxe = pem_to_der(self.opts.pxe_cert)
        if setup != b"\1":
            enrolled = efi_variable("db", SECURITY_GUID) or b""
            if self.restoring and not self.applying and not cert.exists():
                self.note("Whether the firmware has the Secure Boot keys can only be said once they're back from the backup")
                return
            if not cert.exists() or pem_to_der(cert) not in enrolled:
                self.note(
                    "The firmware has other Secure Boot keys, so it won't boot this system while Secure Boot is on. "
                    "Put it into Setup Mode (clear its keys), boot the installer again and run foxden-install"
                )
                return
            self.good("Secure Boot keys enrolled in the firmware")
            if pxe not in enrolled:
                self.note("The firmware doesn't have foxden_pxe.crt, so the installer only boots with Secure Boot off")
            return
        if self.opts.no_enroll:
            self.note("The firmware is in Setup Mode, and --no-enroll leaves it there: Secure Boot is off")
            return

        def enroll() -> None:
            base = self.secure_boot_dir()
            pairs = {n: [base / f"keys/{n}/{n}{s}" for s in (".key", ".pem")] for n in ("PK", "KEK")}
            missing = [n for n, files in pairs.items() if not any(f.exists() for f in files)]
            if missing:
                self.create_secure_boot_keys(missing)
            with self.secure_boot_work() as work:
                shutil.copytree(base / "keys", work / "keys")
                if (base / "GUID").exists():
                    shutil.copy(base / "GUID", work / "GUID")
                else:
                    (work / "GUID").write_text(output("uuidgen"))
                custom = work / "keys/custom/db/foxden_pxe.der"
                custom.parent.mkdir(parents=True)
                custom.write_bytes(pxe)
                for name, guid in (("db", SECURITY_GUID), ("KEK", GLOBAL_GUID), ("PK", GLOBAL_GUID)):
                    variable = EFIVARS / f"{name}-{guid}"
                    if variable.exists():
                        run("chattr", "-i", variable, check=False)
                builtin = ["--firmware-builtin"] if efi_variable("dbDefault", GLOBAL_GUID) else []
                # Microsoft's too: they sign the option ROMs of graphics and network cards
                config = ["--disable-landlock", "--config", str(self.sbctl_config(work))]
                run("sbctl", *config, "enroll-keys", "--microsoft", "--custom", *builtin)
            enrolled = efi_variable("db", SECURITY_GUID) or b""
            if pem_to_der(cert) not in enrolled or pxe not in enrolled:
                raise Abort("The firmware didn't take the Secure Boot keys")

        text = "enroll the Secure Boot keys in the firmware: ours, foxden_pxe's (for the installer) and Microsoft's"
        self.step("enroll", text, enroll)

    # Secrets

    def flake_source(self) -> Path | None:
        """The nix/ directory of the flake"""
        if self.opts.manifest is not None:
            return self.opts.manifest.parent
        if self.source is None:
            # Not "nix flake metadata", whose path isn't in the store: it only says where it would be
            data = load(output("nix", "flake", "prefetch", "--refresh", "--json", self.opts.flake))
            source = Path(str(data["storePath"])) / str(data["locked"].get("dir", ""))
            if not (source / "flake.nix").exists():
                raise Abort(f"{self.opts.flake} has no flake.nix in {source}")
            self.source = source
        return self.source

    def age_environment(self) -> list[dict[str, str | None]]:
        """The identities to try: the host's own, and one given in SOPS_AGE_KEY or SOPS_AGE_KEY_FILE"""
        found: list[dict[str, str | None]] = []
        private = self.ed25519_key()
        if private is not None:
            key = output("ssh-to-age", "-private-key", "-i", private, check=False)
            if key:
                found.append({"SOPS_AGE_KEY": key, "SOPS_AGE_KEY_FILE": None, "SOPS_AGE_SSH_PRIVATE_KEY_FILE": None})
        if "SOPS_AGE_KEY" in os.environ or "SOPS_AGE_KEY_FILE" in os.environ:
            found.append({})
        return found

    def ed25519_key(self) -> Path | None:
        for key in self.manifest["hostKeys"]:
            path = self.persist / key["path"].lstrip("/")
            if key["type"] == "ed25519" and os.path.ismount(self.root / "nix") and path.exists():
                return path
        return None

    def decrypt(
        self, name: str, binary: bool = False, host_only: bool = False, extract: str | None = None
    ) -> bytes | None:
        source = self.flake_source()
        if source is None or not (source / "secrets" / name).exists():
            return None
        kind = ["--input-type", "binary", "--output-type", "binary"] if binary else []
        kind += ["--extract", f'["{extract}"]'] if extract else []
        identities = self.age_environment()
        if host_only:
            identities = [i for i in identities if i]
        for env in identities:
            result = run("sops", "decrypt", *kind, source / "secrets" / name, check=False, env=env)
            if result.returncode == 0:
                return result.stdout
        return None

    def locked_secrets(self) -> list[str]:
        """The sops files the host's key doesn't open"""
        files = list(self.manifest["sopsFiles"])
        files += [p["keyFile"] for p in self.manifest["pools"].values() if p["keyFile"] not in files]
        source = self.flake_source()

        def is_binary(name: str) -> bool:
            return not name.endswith((".yaml", ".json"))

        if source is None:
            return files
        return [f for f in files if self.decrypt(f, binary=is_binary(f), host_only=True) is None]

    def sops_instructions(self) -> str:
        """What to change in the repository so that the host can read its secrets"""
        host = self.opts.host
        private = self.ed25519_key()
        if private is None:
            return "The host has no SSH host key yet. foxden-install makes one, and then says what to change in sops."
        locked = self.locked_secrets()
        public = private.with_name(private.name + ".pub")
        recipient = output("ssh-to-age", "-i", public)
        lines = []
        if locked:
            source = self.flake_source()
            rules = (source / ".sops.yaml").read_text() if source and (source / ".sops.yaml").exists() else ""
            match = re.search(rf"^\s*- &device_{re.escape(host)} (age1\w+)", rules, re.MULTILINE)
            lines += [f"{host} can't read its secrets yet. In nix/.sops.yaml, replace its key:", ""]
            if match and match[1] != recipient:
                lines.append(f"  -  - &device_{host} {match[1]}")
            if match and match[1] == recipient:
                lines[0] = f"{host}'s key is in nix/.sops.yaml, but not in these files:"
            else:
                lines.append(f"  +  - &device_{host} {recipient}")
            lines += ["", "Then, in nix/, with your own key:", ""]
            lines += [f"  sops updatekeys --yes secrets/{name}" for name in locked]
            lines.append("")
        else:
            lines += [f"{host}'s key ({recipient}) opens all of its secrets: nothing to change in sops.", ""]
        lines += self.sshfp_instructions()
        return "\n".join(lines).rstrip()

    def sshfp_instructions(self) -> list[str]:
        source = self.flake_source()
        name = f"{self.opts.host}.foxden.network"
        records: list[str] = []
        for key in self.manifest["hostKeys"]:
            public = self.persist / (key["path"].lstrip("/") + ".pub")
            if public.exists():
                text = output("ssh-keygen", "-r", "x", "-f", public, check=False)
                # RSA, ECDSA and Ed25519, as ssh-keyscan -D has them
                records += re.findall(r"SSHFP ([134] \d+ [0-9a-f]+)$", text, re.MULTILINE)
        path = source / "landevices/sshfp/records" / name if source else None
        current = set(path.read_text().split("\n")) - {""} if path and path.exists() else set()
        # update.sh scans a running sshd, which may not offer every key: only what's wrong matters
        if not current or current <= set(records):
            return []
        return [f"Its SSHFP records changed, too. nix/landevices/sshfp/records/{name} is now:", "", *records, ""]

    # The system

    def installed(self) -> Path | None:
        """The store path of the system that's installed, as seen from there"""
        profiles = self.root / "nix/var/nix/profiles"
        link = profiles / "system"
        if not os.path.ismount(self.root / "nix") or not link.is_symlink():
            return None
        target = os.readlink(link)
        generation = profiles / os.path.basename(target)
        if generation.is_symlink():
            target = os.readlink(generation)
        return Path(target) if resolve_in(self.root, f"{target}/init").exists() else None

    def esps(self) -> list[str]:
        found = []
        for name, spec in self.manifest["disks"].items():
            for part in spec["partitions"]:
                if part["content"]["type"] == "esp" and self.disks[name] is not None:
                    found.append(str(part["content"]["mount"]))
        return found

    def boots(self, mount: str, system: Path) -> bool:
        """Whether the ESP boots this system, and the firmware will let it"""
        path = self.root / mount.lstrip("/") / "EFI/BOOT/bootx64.efi"
        if not path.exists():
            return False
        if f"init={system}/init".encode() not in path.read_bytes():
            return False
        if not self.manifest["secureBoot"]:
            return True
        cert = self.secure_boot_dir() / "keys/db/db.pem"
        return cert.exists() and run("sbverify", "--cert", cert, path, check=False).returncode == 0

    def ensure_system(self) -> None:
        if self.opts.no_system:
            return
        system = self.installed()
        temporary = system is not None and resolve_in(self.root, f"{system}/etc/foxden/bringup").exists()
        readable = not self.locked_secrets()
        if system is None:
            reason = "install"
        elif temporary and readable and not self.want_bringup:
            reason = "replace the bring-up system, now that the secrets can be read, with"
        elif self.opts.update:
            reason = "update to"
        else:
            self.good(f"System installed: {system}" + (" (bring-up, without secrets)" if temporary else ""))
            broken = [m for m in self.esps() if not self.boots(m, system)]
            if broken:
                text = f"install the boot loader, as {', '.join(broken)} doesn't boot that system"
                self.step("boot", text, lambda: self.activate(system))
            else:
                self.good(f"Boot loader on {', '.join(self.esps())}")
            return
        which = f"{self.opts.host} from {self.opts.system or self.opts.flake}"
        if not readable or self.want_bringup:
            which += " (without its secrets, unless they can be read by then)"
        self.step("system", f"{reason} {which}", self.build_and_install)

    def build_and_install(self) -> None:
        bringup = self.want_bringup or bool(self.choose_bringup())
        if bringup:
            self.write_password()
        system = self.opts.system or self.build(bringup)
        self.activate(system)

    def choose_bringup(self) -> bool:
        """Once the host has its key: wait for it to be in sops, or do without the secrets for now"""
        while self.locked_secrets():
            print(f"\n{self.sops_instructions()}\n")
            if self.opts.yes:
                return True
            print("Merge that, and press Enter to look again. Or go on without the secrets, to the bring-up")
            print("system: it has no services that need them, but updates itself once they can be read.")
            if input('Enter, or "bringup": ').strip() == "bringup":
                return True
            self.source = None
        return False

    def write_password(self) -> None:
        path = self.root / self.manifest["bringupPasswordFile"].lstrip("/")
        if path.exists():
            return
        password = ""
        if not self.opts.yes:
            password = getpass.getpass("Password for root on the bring-up system (Enter for a random one): ")
        if not password:
            password = secrets.token_hex(6)
            print(f"\nroot's password on the bring-up system: {password}\n")
        path.parent.mkdir(parents=True, exist_ok=True)
        path.parent.chmod(0o700)
        atomic_write(path, run("mkpasswd", "--stdin", "-m", "yescrypt", data=password.encode()).stdout.strip(), 0o600)

    def build(self, bringup: bool) -> Path:
        config = f"{self.opts.flake}#nixosConfigurations.{self.opts.host}.config"
        features = ["--extra-experimental-features", "nix-command flakes"]
        # Packages' own tests take hours, need more than a live system has, and some fail in the store
        # below /mnt. As in nixos-update, the hook that skips them is that of the revision to build
        hook = output("nix", *features, "build", "--no-link", "--print-out-paths", f"{config}.foxDen.nix.skipTestsHook")
        given = os.environ.get("NIX_CONFIG", "")
        env = {"NIX_CONFIG": f"{given}\npre-build-hook = {hook}\n", "FOXDEN_STORE_ROOT": str(self.root)}
        attr = "foxDen.install.bringup" if bringup else "system.build.toplevel"
        link = WORK / "system"
        link.unlink(missing_ok=True)
        args = ["--store", str(self.root), "--extra-substituters", "auto?trusted=1", "--out-link", str(link)]
        run("nix", *features, "build", *args, f"{config}.{attr}", show=True, env=env)
        return Path(os.readlink(link))

    def activate(self, system: Path) -> None:
        # Where the boot loader's hook gets the signing key from: impermanence mounts it once booted
        source, target = self.secure_boot_dir(), self.root / "etc/secureboot"
        if source.exists():
            target.mkdir(parents=True, exist_ok=True)
            run("mount", "--bind", source, target)
        try:
            flags = ["--no-channel-copy", "--no-root-passwd"]
            run("nixos-install", "--root", self.root, "--system", system, *flags, show=True)
        finally:
            if source.exists():
                run("umount", target)
        run("sync")
        for mount in self.esps():
            if not self.boots(mount, system):
                raise Abort(f"The boot loader on {mount} wasn't installed right")

    # All of it

    def survey(self) -> None:
        """One pass over everything: looks if not applying, and otherwise makes what's missing"""
        self.plan = Plan(notes=list(self.disk_notes))
        self.root.mkdir(parents=True, exist_ok=True)
        if os.path.ismount(self.root):
            raise Abort(f"Something is mounted at {self.root}. Unmount it first: umount -R {self.root}")
        # Like the running system's, / is in memory
        run("mount", "-t", "tmpfs", "-o", "mode=755", "none", self.root)
        self.on_cleanup(f"unmount {self.root}", lambda: run("umount", "-R", self.root))
        parts = {name: self.ensure_partitions(name) for name in self.manifest["disks"]}
        for name in self.manifest["raids"]:
            self.ensure_raid(name, parts)
        for name, spec in self.manifest["disks"].items():
            for number, part in enumerate(spec["partitions"], 1):
                if self.disks[name] is None:
                    if part["content"]["type"] not in ("raid", "zfs", "esp"):
                        self.blocked(f"{self.opts.host} needs {self.replaces(name)}, or another disk in its place")
                    continue
                if part["content"]["type"] not in ("raid", "zfs"):
                    self.ensure(parts[name].get(number), part["content"])
        if self.plan.blocked:
            return
        self.ensure_restored()
        if self.plan.blocked:
            return
        self.ensure_host_keys()
        self.ensure_secure_boot_keys()
        self.ensure_system()
        for name in self.manifest["pools"]:
            self.ensure_pool(name, parts)
        self.ensure_enrolled()

    def show_plan(self) -> None:
        plan = self.plan
        print(f"\n{self.opts.host}:")
        for text in plan.good:
            print(f"  ok       {text}")
        for name, text in plan.erase.items():
            print(f"  ERASE    {name}: {text}")
        for text in plan.steps.values():
            print(f"  to do    {text}")
        for text in plan.blocked:
            print(f"  BLOCKED  {text}")
        for text in plan.notes:
            print(f"  note     {text}")
        print(flush=True)

    def confirm(self) -> bool:
        for name, text in self.plan.erase.items():
            if name in self.opts.erase:
                continue
            if self.opts.yes:
                raise Abort(f"{text}. Pass --erase {name} if it may be erased")
            print(f"{text[0].upper()}{text[1:]}. All of that will be LOST.")
            if input(f'Type "{name}" to erase it: ').strip() != name:
                return False
        return self.opts.yes or input('Do all that? Type "yes": ').strip() == "yes"

    def main(self) -> int:
        if self.opts.passphrase_file:
            self.passphrases = [self.opts.passphrase_file.read_bytes().rstrip(b"\n")]
        for module in ("raid1", "dm_mod", "xfs", "vfat"):
            run("modprobe", module, check=False)
        if self.manifest["pools"]:
            run("modprobe", "zfs", check=False)
            # As the host itself, so that its pools don't look like another machine's
            hostid = Path("/sys/module/spl/parameters/spl_hostid")
            if hostid.exists():
                hostid.write_text(str(int(self.manifest["hostId"], 16)))
        self.find_disks()
        self.disk_notes = self.plan.notes
        try:
            self.survey()
            instructions = "" if self.plan.blocked or self.plan.steps else self.sops_instructions()
        finally:
            self.close()
        self.show_plan()
        if self.plan.blocked:
            print("Nothing was changed.")
            return 1
        if not self.plan.steps:
            print(f"{instructions}\n\nNothing to do: nothing was changed.")
            return 0
        if self.opts.check:
            print("Nothing was changed.")
            return 2
        if not self.confirm():
            print("Nothing was changed.")
            return 1
        self.approved = self.plan
        self.applying = True
        try:
            self.survey()
            instructions = self.sops_instructions()
        finally:
            self.close()
        print(f"\n{'=' * 80}\n{instructions}\n")
        for text in self.plan.notes:
            print(f"Note: {text}")
        self.next_steps()
        return 0

    def next_steps(self) -> None:
        if self.opts.no_system:
            print("\nDone.")
            return
        print(f"\nDone. After a reboot, {self.opts.host} asks for its disks' passphrase. To have the TPM unlock them, run")
        print("/etc/foxden/cryptenroll.sh there once Secure Boot is on. On the bring-up system, once the keys above")
        print("are merged, /etc/foxden/nixos/update.sh switches to the full one.")


def parse_args(argv: Sequence[str]) -> Options:
    parser = argparse.ArgumentParser(
        prog="foxden-install",
        description="Installs one of our hosts, or repairs what's missing. Looks first, and asks before it changes anything.",
    )
    parser.add_argument("host", help="fennec, capefox, icefox, islandfox or bengalfox")
    parser.add_argument("--check", action="store_true", help="only look: exits with 2 if there's something to do")
    parser.add_argument("--update", action="store_true", help="also install the flake's newest system")
    parser.add_argument("--bringup", action="store_true", help="install the system without its secrets")
    parser.add_argument(
        "--restore",
        nargs="?",
        const="latest",
        metavar="SNAPSHOT",
        help="bring back /nix/persist (and what else was backed up) from the host's backupmgr backup, latest if not given",
    )
    parser.add_argument("--repo", help="restore from this repository, instead of the one with the newest backup")
    parser.add_argument("--backup-config", type=Path, help="backupmgr's config.json, instead of the one in sops")
    parser.add_argument("--move-persist", action="store_true", help="with --restore: move an existing /nix/persist away")
    parser.add_argument("--flake", default=DEFAULT_FLAKE, help="default: %(default)s")
    parser.add_argument(
        "--disk", action="append", default=[], metavar="NAME=DEVICE", help="use this disk as NAME, or none"
    )
    parser.add_argument("--erase", action="append", default=[], metavar="NAME", help="may be erased, if it's in the way")
    parser.add_argument("--no-enroll", action="store_true", help="leave the firmware's Secure Boot keys alone")
    parser.add_argument("--no-system", action="store_true", help="only the disks and keys")
    parser.add_argument("--root", type=Path, default=Path("/mnt"), help="default: %(default)s")
    parser.add_argument("--yes", action="store_true", help="don't ask (erasing still takes --erase)")
    parser.add_argument("--passphrase-file", type=Path, help="with the disks' passphrase, instead of asking")
    parser.add_argument("--manifest", type=Path, help=argparse.SUPPRESS)  # For tests: instead of the flake's
    parser.add_argument("--system", type=Path, help=argparse.SUPPRESS)  # For tests: a built one
    default_cert = os.environ.get("FOXDEN_PXE_CERT", "")
    parser.add_argument("--pxe-cert", type=Path, default=Path(default_cert), help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    disks = {}
    for item in args.disk:
        name, _, device = str(item).partition("=")
        if not device:
            parser.error(f"--disk {item}: must be NAME=DEVICE")
        disks[name] = device
    return Options(
        host=args.host,
        flake=args.flake,
        root=args.root,
        disks=disks,
        erase=set(args.erase),
        passphrase_file=args.passphrase_file,
        manifest=args.manifest,
        system=args.system,
        pxe_cert=args.pxe_cert,
        check=args.check,
        yes=args.yes,
        update=args.update,
        bringup=args.bringup,
        no_enroll=args.no_enroll,
        no_system=args.no_system,
        restore=args.restore,
        repo=args.repo,
        backup_config=args.backup_config,
        move_persist=args.move_persist,
    )


def fail(text: str) -> NoReturn:
    print(f"foxden-install: {text}", file=sys.stderr)
    sys.exit(1)


def main() -> None:
    opts = parse_args(sys.argv[1:])
    if os.geteuid() != 0:
        fail("run this as root (sudo -i)")
    WORK.mkdir(mode=0o700, parents=True, exist_ok=True)
    try:
        if opts.manifest:
            text = opts.manifest.read_text()
        else:
            print(f"Reading {opts.host}'s config from {opts.flake} ...", flush=True)
            attr = f"{opts.flake}#nixosConfigurations.{opts.host}.config.foxDen.install.manifest"
            text = output("nix", "--extra-experimental-features", "nix-command flakes", "eval", "--refresh", "--json", attr)
        manifest = cast("Manifest", json.loads(text))  # Typed by nix/modules/nixos/install.nix
        if not manifest["disks"]:
            fail(f"{opts.host} has no foxDen.install.disks")
        sys.exit(Installer(opts, manifest).main())
    except Abort as e:
        fail(str(e))
    except (KeyboardInterrupt, EOFError):
        fail("stopped. Run it again to go on from here")


if __name__ == "__main__":
    main()
