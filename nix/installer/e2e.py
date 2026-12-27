#!/usr/bin/env python3
"""
Installs a host from nothing in a VM, with the real installer image, and boots what it installed.

    ./e2e.py fennec [--dir DIR]

The VM has the host's disks (sizes and serial numbers), UEFI with Secure Boot in Setup Mode and a
TPM. It gets a copy of this checkout, in which all secrets are made up, over HTTP, and store paths
from this machine's store (then from the usual caches). It goes through what somebody would do:

1. boot the installer and run foxden-install, answering its questions, up to the bring-up system
2. run it again: nothing to do, and nothing written to the disks
3. boot the bring-up system with Secure Boot on, and enroll the TPM
4. put the host's key into sops, boot the installer again (now it needs its signature) and install
   the full system, with its ZFS pools
5. boot that, unlocked by the TPM, and look at its secrets, mounts and pools
6. boot the installer once more: nothing to do, and nothing written
7. with backupmgr on the host: back it up, lose all of its disks, restore it with --restore, and
   boot that, with its old keys

Installed systems never get a network, as they believe that they are the real ones. Needs KVM,
about 16 GB of memory and room for the host's closure in DIR. Not in CI. The states between
nothing and all of it are what foxden-install/tests.nix is for.
"""

from __future__ import annotations

import argparse
import codecs
import contextlib
import functools
import http.server
import json
import os
import re
import secrets
import shutil
import socket
import subprocess
import sys
import tarfile
import threading
import time
import traceback
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path
from typing import Any

REPO = Path(__file__).resolve().parents[2]
PASSPHRASE = "e2e passphrase"
BRINGUP_PASSWORD = "e2e-bringup"
ROOT_PASSWORD = "e2e-root"
CONSOLE = """\
  boot.kernelParams = lib.mkAfter [ "console=ttyS0,115200" ];
  systemd.services."serial-getty@ttyS0".enable = true;
"""
PROMPT = "e2e-prompt# "
ESCAPES = re.compile(r"\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1bP[^\x1b]*\x1b\\|\x1b\[[0-9;?>]*[A-Za-z]|\x1b[=>M]|\r")
RESTIC = "10.0.2.100:8000"  # In the VM: the restic server that servers() runs


@dataclass
class Hardware:
    bus: str
    size: str
    model: str = ""


NVME_2T = Hardware("nvme", "1863G")
SSD_480G = Hardware("sata", "447G", "INTEL SSDSC2BB480G7")
DISKS: dict[str, dict[str, Hardware]] = {
    "fennec": {"main": Hardware("nvme", "3726G")},
    "capefox": {"main": NVME_2T},
    "islandfox": {"root0": NVME_2T, "root1": NVME_2T},
    "icefox": {
        "root0": SSD_480G,
        "root1": SSD_480G,
        "tank0": Hardware("sata", "7452G", "HGST HUS728T8TALE6L1"),
        "tank1": Hardware("sata", "7452G", "HGST HUS728T8TALE6L1"),
    },
    "bengalfox": {
        "root0": NVME_2T,
        "root1": NVME_2T,
        "ssd0": Hardware("sata", "3577G", "P1633N38 EMC3840"),
        "ssd1": Hardware("sata", "3577G", "P1633N38 EMC3840"),
        **{f"hdd{i}": Hardware("sata", "18626G", "OOS20000G") for i in range(8)},
    },
}

# Only in the VM's copy: a console to log in on, and a package that only builds without its tests
E2E_MODULE = """
{ lib, pkgs, ... }:
{
CONSOLE  environment.etc."foxden/e2e".source = pkgs.stdenv.mkDerivation {
    name = "e2e-failing-tests-SEED";
    dontUnpack = true;
    doCheck = true;
    checkPhase = "echo these tests always fail; exit 1";
    installPhase = "echo ok > $out";
  };
}
"""


def sh(*args: str | Path, data: bytes | None = None, cwd: Path | None = None) -> str:
    result = subprocess.run([str(a) for a in args], input=data, stdout=subprocess.PIPE, cwd=cwd, check=True)
    return result.stdout.decode()


def nixpkgs(name: str, output: str = "") -> Path:
    """The path of a package of the flake's nixpkgs"""
    installable = f"nixpkgs#{name}{'^' + output if output else ''}"
    paths = sh("nix", "build", "--inputs-from", REPO / "nix", installable, "--no-link", "--print-out-paths")
    return next(Path(p) for p in paths.split() if (Path(p) / "bin").exists())


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


def own_console(host: str) -> bool:
    """Whether it has a serial console already, which is on ttyS1. Linux only takes one of them"""
    return "console=ttyS1" in (REPO / f"nix/systems/x86_64-linux/{host}/base.nix").read_text()


class QuietHandler(http.server.SimpleHTTPRequestHandler):
    def log_message(self, format: str, *args: object) -> None:
        pass


class Flake:
    """The checkout as the VM sees it, with made up secrets"""

    def __init__(self, host: str, work: Path, resume: bool) -> None:
        self.host = host
        self.src = work / "src"
        self.www = work / "www"
        self.admin = work / "admin.age"
        if resume:
            return
        self.tools = {name: nixpkgs(name) / "bin" for name in ("age", "sops", "mkpasswd")}
        shutil.rmtree(self.src, ignore_errors=True)
        self.www.mkdir(exist_ok=True)
        for name in sh("git", "ls-files", "-z", cwd=REPO).split("\0"):
            if name and (REPO / name).is_file():
                target = self.src / name
                target.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy(REPO / name, target, follow_symlinks=False)
        module = E2E_MODULE.replace("SEED", secrets.token_hex(4))
        module = module.replace("CONSOLE", "" if own_console(host) else CONSOLE)
        (self.src / f"nix/systems/x86_64-linux/{host}/e2e.nix").write_text(module)

        self.admin.unlink(missing_ok=True)
        sh(self.tools["age"] / "age-keygen", "-pq=false", "-o", self.admin)
        self.recipient = sh(self.tools["age"] / "age-keygen", "-y", self.admin).strip()
        root_hash = sh(self.tools["mkpasswd"] / "mkpasswd", "--stdin", "-m", "yescrypt", data=ROOT_PASSWORD.encode())
        self.plain: dict[str, bytes] = {}
        for path in sorted((self.src / "nix/secrets").iterdir()):
            if path.suffix == ".yaml":
                values = {k: self.fake(k, root_hash.strip()) for k in re.findall(r"^([\w.-]+):", path.read_text(), re.MULTILINE)}
                values.pop("sops", None)
                self.plain[path.name] = json.dumps(values).encode()
            else:
                self.plain[path.name] = secrets.token_bytes(32)
        self.merge(None)

    def fake(self, key: str, root_hash: str) -> str:
        if key.endswith("password-hash"):
            return root_hash
        if key == "backupmgr":
            backup = ["--exclude-caches", "/nix/persist"]
            repos = {"e2e": {"uri": f"rest:http://{RESTIC}/e2e", "password": "e2e"}}
            environment = ["RESTIC_CACHE_DIR=/var/cache/restic"]
            return json.dumps({"args": {"default": [], "backup": backup}, "environment": environment, "repos": repos})
        # Nix includes these
        return "" if key in ("nix-config", "github-token-env") else "e2e"

    def merge(self, host_key: str | None) -> None:
        """What a merged PR with the host's key does"""
        recipients = ",".join([self.recipient, *([host_key] if host_key else [])])
        for name, data in self.plain.items():
            is_yaml = name.endswith(".yaml")
            formats = ["json", "yaml"] if is_yaml else ["binary", "json"]
            text = sh(
                *(self.tools["sops"] / "sops", "encrypt", "--age", recipients),
                *("--input-type", formats[0], "--output-type", formats[1], "/dev/stdin"),
                data=data,
                cwd=Path("/"),  # Away from our .sops.yaml
            )
            (self.src / "nix/secrets" / name).write_text(text)
        if host_key:
            rules = self.src / "nix/.sops.yaml"
            rules.write_text(re.sub(rf"(&device_{self.host}) \S+", rf"\1 {host_key}", rules.read_text()))
        with tarfile.open(self.www / "core.tar.gz.new", "w:gz", compresslevel=1) as tar:
            tar.add(self.src, "core")
        os.rename(self.www / "core.tar.gz.new", self.www / "core.tar.gz")


class VM:
    def __init__(self, host: str, work: Path, memory: int, cores: int, resume: bool) -> None:
        self.host = host
        self.work = work
        self.memory = memory
        self.cores = cores
        self.process: subprocess.Popen[bytes] | None = None
        self.tpm: subprocess.Popen[bytes] | None = None
        self.serial: socket.socket | None = None
        self.buffer = ""
        self.log = (work / "console.log").open("a", encoding="utf-8")
        self.qemu = nixpkgs("qemu_kvm") / "bin"
        self.swtpm = nixpkgs("swtpm") / "bin/swtpm"
        self.socat = nixpkgs("socat") / "bin/socat"
        expression = "p: (p.OVMF.override { secureBoot = true; }).fd"
        flake = f"(builtins.getFlake \"git+file://{REPO}?dir=nix\").inputs.nixpkgs.legacyPackages.x86_64-linux"
        firmware = sh("nix", "build", "--impure", "--no-link", "--print-out-paths", "--expr", f"({expression}) {flake}")
        self.firmware = Path(firmware.split()[0]) / "FV"
        if not resume:
            shutil.copy(self.firmware / "OVMF_VARS.fd", work / "vars.fd")
            (work / "vars.fd").chmod(0o600)
            shutil.rmtree(work / "tpm", ignore_errors=True)
            (work / "tpm").mkdir()
        manifest = json.loads(
            sh("nix", "eval", "--json", f"{REPO}/nix#nixosConfigurations.{host}.config.foxDen.install.manifest")
        )
        self.serials = {name: str(spec["serial"]) for name, spec in manifest["disks"].items()}
        self.manifest: dict[str, Any] = manifest
        self.restic = 0
        if not resume:
            self.new_disks()

    def new_disks(self) -> None:
        for name in self.serials:
            image = self.work / f"{name}.qcow2"
            image.unlink(missing_ok=True)
            sh(self.qemu / "qemu-img", "create", "-q", "-f", "qcow2", image, DISKS[self.host][name].size)

    def start(self, installer: bool) -> None:
        self.raw = self.partial = ""
        self.decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")
        print(f"\n### {'Installer' if installer else 'Installed system'}", flush=True)
        for name in ("tpm.sock", "serial.sock"):
            (self.work / name).unlink(missing_ok=True)
        state = f"dir={self.work}/tpm"
        socket_path = f"type=unixio,path={self.work}/tpm.sock"
        self.tpm = subprocess.Popen(
            [self.swtpm, "socket", "--tpm2", "--tpmstate", state, "--ctrl", socket_path, "--terminate"]
        )
        args: list[str | Path] = [self.qemu / "qemu-system-x86_64", "-nodefaults", "-display", "none", "-no-reboot"]
        args += ["-machine", "q35,smm=on,accel=kvm", "-cpu", "host", "-smp", str(self.cores), "-m", f"{self.memory}G"]
        args += ["-global", "driver=cfi.pflash01,property=secure,value=on", "-device", "virtio-rng-pci"]
        args += ["-drive", f"if=pflash,format=raw,unit=0,readonly=on,file={self.firmware}/OVMF_CODE.fd"]
        args += ["-drive", f"if=pflash,format=raw,unit=1,file={self.work}/vars.fd"]
        args += ["-chardev", f"socket,id=tpm,path={self.work}/tpm.sock"]
        args += ["-tpmdev", "emulator,id=tpm0,chardev=tpm", "-device", "tpm-crb,tpmdev=tpm0"]
        args += ["-chardev", f"socket,id=serial,path={self.work}/serial.sock,server=on,wait=off"]
        # ttyS0, then ttyS1
        ports = ["chardev:serial", "null"]
        if own_console(self.host) and not installer:
            ports.reverse()
        args += ["-serial", ports[0], "-serial", ports[1]]
        # An installed system must never reach the real ones
        net = f"user,id=net,restrict={'off' if installer else 'on'},guestfwd=tcp:{RESTIC}-cmd:"
        # A command is started for every connection. With tcp: there'd be one for all of them
        net += f"{self.socat} STDIO TCP:127.0.0.1:{self.restic}"
        args += ["-netdev", net, "-device", "e1000e,netdev=net,mac=52:54:00:12:34:56"]
        sata = [name for name in self.serials if DISKS[self.host][name].bus == "sata"]
        for i in range(0, len(sata), 6):
            args += ["-device", f"ich9-ahci,id=ahci{i // 6}"]
        for index, (name, serial) in enumerate(self.serials.items(), 1):
            options = "format=qcow2,if=none,cache=unsafe,discard=unmap,detect-zeroes=unmap"
            args += ["-drive", f"file={self.work}/{name}.qcow2,id={name},{options}"]
            hardware = DISKS[self.host][name]
            if hardware.bus == "nvme":
                args += ["-device", f"nvme,drive={name},serial={serial},bootindex={index}"]
            else:
                position = sata.index(name)
                bus = f"bus=ahci{position // 6}.{position % 6},model={hardware.model}"
                args += ["-device", f"ide-hd,drive={name},serial={serial},{bus},bootindex={index}"]
        if installer:
            args += ["-drive", f"file={self.work}/usb.img,id=usb,format=raw,if=none,readonly=on"]
            args += ["-device", "qemu-xhci", "-device", "usb-storage,drive=usb,removable=on,bootindex=0"]
        while not (self.work / "tpm.sock").exists():
            time.sleep(0.1)
        self.process = subprocess.Popen(args)
        self.buffer = ""
        while True:
            self.serial = socket.socket(socket.AF_UNIX)
            try:
                self.serial.connect(str(self.work / "serial.sock"))
                break
            except OSError:
                self.serial.close()
                if self.process.poll() is not None:
                    raise RuntimeError("QEMU didn't start") from None
                time.sleep(0.2)
        self.serial.settimeout(1)

    def read(self) -> None:
        assert self.serial and self.process
        try:
            data = self.serial.recv(65536)
        except TimeoutError:
            data = b""
        if not data and self.process.poll() is not None:
            raise RuntimeError(f"The VM is gone. Last output:\n{self.buffer[-3000:]}")
        text = self.decoder.decode(data)
        self.log.write(text)
        self.log.flush()
        # fish asks what kind of terminal this is, and drops what's typed until it knows
        self.raw = (self.raw + text)[-65536:]
        while question := re.search(r"\x1b\[0?c", self.raw):
            self.raw = self.raw[question.end() :]
            self.serial.sendall(b"\x1b[?6c")
        # An escape sequence may come in two halves: the first one waits
        text = self.partial + text
        half = re.search(r"\x1b(\][^\x07\x1b]*\x1b?|P[^\x1b]*\x1b?|\[[0-9;?>]*)?$", text)
        self.partial = half[0] if half and len(half[0]) < 4096 else ""
        text = text[: len(text) - len(self.partial)]
        self.buffer += ESCAPES.sub("", text)

    def expect(self, *patterns: str, timeout: float = 300) -> tuple[int, str]:
        """Waits for the first of these, and returns its index and all up to its end"""
        end = time.monotonic() + timeout
        while True:
            matches = [(m.end(), i) for i, p in enumerate(patterns) if (m := re.search(p, self.buffer))]
            if matches:
                position, index = min(matches)
                before, self.buffer = self.buffer[:position], self.buffer[position:]
                return index, before
            if time.monotonic() > end:
                raise RuntimeError(f"No {patterns} after {timeout} s. Last output:\n{self.buffer[-3000:]}")
            self.read()

    def send(self, text: str) -> None:
        assert self.serial
        self.serial.sendall(f"{text}\n".encode())

    def run(self, command: str, timeout: float = 120, check: bool = True) -> str:
        self.send(f"{command}; echo e2e-status=$?")
        _, text = self.expect(r"e2e-status=\d+\n", timeout=timeout)
        self.expect(re.escape(PROMPT))
        status = re.search(r"e2e-status=(\d+)\n$", text)
        assert status
        if check and status[1] != "0":
            raise RuntimeError(f"{command} failed ({status[1]}):\n{text[-3000:]}")
        return text.rsplit("e2e-status=", 1)[0]

    def shell(self) -> None:
        """A plain one, without anything that redraws the line"""
        self.send("exec env -u PROMPT_COMMAND TERM=dumb bash --norc --noprofile --noediting")
        time.sleep(1)
        self.send(f"stty -echo cols 200; PS1='{PROMPT}'; dmesg -n 1; kill -s RTMIN+21 1")  # The latter stops systemd's messages
        self.expect(re.escape(PROMPT))
        time.sleep(1)
        self.read()
        self.buffer = ""

    def boot_installer(self, environment: str) -> None:
        self.start(installer=True)
        self.expect(r"nixos@[\w-]+:~\]\$", timeout=300)
        self.send("sudo -i")
        self.expect(r"root@[\w-]+:~\]#")
        self.shell()
        self.run("until curl -sfo /dev/null http://10.0.2.2:$PORT/; do sleep 1; done".replace("$PORT", environment))

    def boot_system(self, password: str, unlocks_itself: bool) -> None:
        self.start(installer=False)
        while True:
            index, _ = self.expect(r"(?i)(passphrase|pin)[^\n]*: ?", r"login: ", timeout=600)
            if index == 1:
                break
            if unlocks_itself:
                raise RuntimeError("The TPM didn't unlock the disks")
            self.send(PASSPHRASE)
        self.send("root")
        self.expect("Password: ")
        self.send(password)
        self.expect(r"root@[^\n]*[#>] ?")
        self.shell()

    def stop(self) -> None:
        assert self.process
        self.send("systemctl poweroff")
        with contextlib.suppress(RuntimeError):
            end = time.monotonic() + 300
            while time.monotonic() < end:
                self.read()
        self.process.wait(timeout=30)

    def kill(self) -> None:
        for process in (self.process, self.tpm):
            if process and process.poll() is None:
                process.kill()
                process.wait()


def written(vm: VM) -> str:
    return vm.run("sync; for d in /sys/block/{nvme,sd}*; do [ $(cat $d/removable) = 1 ] || echo $d $(awk '{print $7}' $d/stat); done")


def unchanged(vm: VM, install: str) -> str:
    """Runs it on a finished system, which must not write a thing"""
    before = written(vm)
    vm.send(f"{install}; echo e2e-status=$?")
    index, text = vm.expect(r"Passphrase of [^\n]*: ", r"e2e-status=\d+\n", timeout=900)
    while index == 0:
        vm.send(PASSPHRASE)
        index, more = vm.expect(r"Passphrase of [^\n]*: ", r"e2e-status=\d+\n", timeout=900)
        text += more
    vm.expect(re.escape(PROMPT))
    print(text)
    assert "e2e-status=0" in text and "Nothing to do" in text, "There was something to do"
    after = written(vm)
    assert before == after, f"It wrote to the disks:\n{before}\n{after}"
    return text


def install(vm: VM, command: str, answers: dict[str, str]) -> str:
    """Runs it like a person would, answering its questions"""
    questions = {
        r'Type "yes": ': "yes",
        r"New passphrase for [^\n]*: ": PASSPHRASE,
        r"Once more: ": PASSPHRASE,
        r"Passphrase of [^\n]*: ": PASSPHRASE,
        **answers,
    }
    patterns = [r"e2e-status=\d+\n", *questions]
    vm.send(f"{command}; echo e2e-status=$?")
    everything = ""
    while True:
        index, text = vm.expect(*patterns, timeout=3 * 3600)
        print(text, flush=True)
        everything += text
        if index == 0:
            break
        vm.send(list(questions.values())[index - 1])
    vm.expect(re.escape(PROMPT))
    assert "e2e-status=0" in everything, "foxden-install failed"
    return everything


def make_usb(work: Path, image: Path | None) -> None:
    """The installer on a USB stick, signed with a key made for this test"""
    unsigned = image
    if unsigned is None:
        attr = f"{REPO}/nix#installer.x86_64-linux.config.system.build.uki"
        unsigned = Path(sh("nix", "build", attr, "--no-link", "--print-out-paths").strip()) / "nixos.efi"
    openssl = nixpkgs("openssl", "bin") / "bin/openssl"
    key, cert, signed = work / "pxe.key", work / "www/pxe.crt", work / "signed.efi"
    if not key.exists():
        subject = ["-subj", "/CN=foxden e2e", "-days", "30", "-nodes"]
        sh(openssl, "req", "-x509", "-newkey", "rsa:2048", "-keyout", key, "-out", cert, *subject)
    sh(nixpkgs("sbsigntool") / "bin/sbsign", "--key", key, "--cert", cert, "--output", signed, unsigned)
    usb = work / "usb.img"
    usb.unlink(missing_ok=True)
    with usb.open("wb") as f:
        f.truncate(signed.stat().st_size + (64 << 20))
    sh(nixpkgs("dosfstools") / "bin/mkfs.vfat", "-F", "32", usb)
    mtools = nixpkgs("mtools") / "bin"
    sh(mtools / "mmd", "-i", usb, "::EFI", "::EFI/BOOT")
    sh(mtools / "mcopy", "-i", usb, signed, "::EFI/BOOT/BOOTX64.EFI")
    signed.unlink()


@contextlib.contextmanager
def servers(work: Path) -> Iterator[tuple[int, int, int, str]]:
    """The flake, this machine's store as a binary cache, and a restic server"""
    handler = functools.partial(QuietHandler, directory=str(work / "www"))
    www = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
    threading.Thread(target=www.serve_forever, daemon=True).start()
    port = free_port()
    key = work / "cache.key"
    key.unlink(missing_ok=True)
    key.write_text(sh("nix", "key", "generate-secret", "--key-name", "e2e"))
    public = sh("nix", "key", "convert-secret-to-public", data=key.read_bytes())
    config = work / "harmonia.toml"
    config.write_text(f'bind = "127.0.0.1:{port}"\nworkers = 4\npriority = 10\nsign_key_paths = ["{key}"]\n')
    environment = os.environ | {"CONFIG_FILE": str(config), "RUST_LOG": "warn"}
    binaries = nixpkgs("harmonia") / "bin"
    program = binaries / ("harmonia-cache" if (binaries / "harmonia-cache").exists() else "harmonia")
    cache = subprocess.Popen([program], env=environment)
    repos = work / "restic"
    shutil.rmtree(repos, ignore_errors=True)
    restic_port = free_port()
    server = nixpkgs("restic-rest-server") / "bin/rest-server"
    restic = subprocess.Popen([server, "--no-auth", "--path", repos, "--listen", f"127.0.0.1:{restic_port}"])
    try:
        yield int(www.server_address[1]), port, restic_port, public.strip()
    finally:
        cache.terminate()
        restic.terminate()
        www.shutdown()


def test(host: str, work: Path, memory: int, cores: int, image: Path | None, resume: bool) -> None:
    (work / "www").mkdir(parents=True, exist_ok=True)
    (work / "console.log").unlink(missing_ok=True)
    if not resume:
        (work / "pxe.key").unlink(missing_ok=True)
    flake = Flake(host, work, resume)
    make_usb(work, image)
    vm = VM(host, work, memory, cores, resume)
    with servers(work) as (www, cache, vm.restic, public):
        settings = f"extra-substituters = http://10.0.2.2:{cache}\\nextra-trusted-public-keys = {public}\\n"
        settings += "extra-experimental-features = nix-command flakes"
        prepare = f"curl -sfo /run/pxe.crt http://10.0.2.2:{www}/pxe.crt; export FOXDEN_PXE_CERT=/run/pxe.crt; "
        prepare += f"export NIX_CONFIG=$(printf '{settings}')"
        command = f"foxden-install {host} --flake 'tarball+http://10.0.2.2:{www}/core.tar.gz?dir=nix'"
        questions = {r'Enter, or "bringup": ': "bringup", r"Password for root [^\n]*: ": BRINGUP_PASSWORD}
        try:
            if resume:
                test_restore(vm, flake, prepare, command, www)
                return
            vm.boot_installer(str(www))
            vm.run(prepare)
            text = install(vm, command, questions)
            match = re.search(rf"\+  - &device_{host} (age1\w+)", text)
            assert match, "It didn't say which key to put into sops"
            host_key = match[1]
            assert re.search(rf"-  - &device_{host} age1", text), "It didn't say which key to replace in sops"
            assert "SSHFP" in text, "It didn't say that the SSHFP records changed"
            text = unchanged(vm, command)
            assert host_key in text
            # The package whose tests fail was built, so the hook skipped them
            vm.stop()

            vm.boot_system(BRINGUP_PASSWORD, unlocks_itself=False)
            check_system(vm, bringup=True)
            vm.send("/etc/foxden/cryptenroll.sh; echo e2e-status=$?")
            while vm.expect(r"(?i)passphrase[^\n]*: ?", r"e2e-status=0\n", r"e2e-status=[1-9]")[0] == 0:
                vm.send(PASSPHRASE)
            vm.stop()

            flake.merge(host_key)
            vm.boot_installer(str(www))
            vm.run(prepare)
            text = install(vm, command, {})
            assert "replace the bring-up system" in text
            assert "nothing to change in sops" in text
            vm.stop()

            vm.boot_system(ROOT_PASSWORD, unlocks_itself=True)
            check_system(vm, bringup=False)
            vm.stop()

            vm.boot_installer(str(www))
            vm.run(prepare)
            unchanged(vm, command)
            vm.stop()

            if vm.manifest["backups"]:
                test_restore(vm, flake, prepare, command, www)
        finally:
            vm.kill()


def test_restore(vm: VM, flake: Flake, prepare: str, command: str, www: int) -> None:
    fingerprints = "for f in /etc/ssh/ssh_host_*.pub /etc/machine-id /etc/secureboot/keys/db/db.pem /root/precious; do sha256sum $f; done"
    vm.boot_system(ROOT_PASSWORD, unlocks_itself=True)
    vm.run("echo precious > /root/precious")
    before = vm.run(fingerprints)
    # Our servers' network config doesn't know this network card
    vm.run("nic=$(basename $(dirname $(grep -l 52:54:00:12:34:56 /sys/class/net/*/address | head -n1)))")
    vm.run("ip link set $nic up; ip addr replace 10.0.2.15/24 dev $nic; sleep 3")
    config = "BACKUPMGR_CONFIG=/etc/backupmgr/config.json"
    vm.run(f"{config} backupmgr --mode=exec init", timeout=300)
    # Whether it worked is in the journal, which also says why not
    text = vm.run("systemctl start --wait backupmgr-backup; journalctl -u backupmgr-backup -n 30 --no-pager", timeout=3600)
    assert re.search(r"snapshot \w+ saved", text), f"The backup failed:\n{text}"
    print(vm.run(f"{config} backupmgr --mode=exec snapshots"))
    vm.stop()

    vm.new_disks()
    vm.boot_installer(str(www))
    vm.run(prepare)
    # As if it never got back: only the admin's key opens the backup's password
    admin = next(line for line in flake.admin.read_text().splitlines() if line.startswith("AGE-SECRET-KEY-"))
    text = install(vm, f"{command} --restore", {r"Your own age key [^\n]*: ": admin})
    assert "restore /nix/persist" in text and "nothing to change in sops" in text
    text = unchanged(vm, command)
    vm.stop()

    vm.boot_system(ROOT_PASSWORD, unlocks_itself=False)
    check_system(vm, bringup=False)
    after = vm.run(fingerprints)
    assert before == after, f"Not what was backed up:\n{before}\n{after}"
    vm.stop()


def check_system(vm: VM, bringup: bool) -> None:
    vm.run("timeout 600 systemctl is-system-running --wait", timeout=660, check=False)
    assert vm.run("hostname").strip() == vm.host
    secure = vm.run("od -An -tu1 /sys/firmware/efi/efivars/SecureBoot-*").split()
    assert secure[-1] == "1", "Secure Boot is off"
    vm.run(f"test {'' if bringup else '!'} -e /etc/foxden/bringup")
    assert vm.run("cat /etc/foxden/e2e").strip() == "ok"
    for spec in vm.manifest["disks"].values():
        for part in spec["partitions"]:
            if part["content"]["mount"]:
                vm.run(f"findmnt {part['content']['mount']}")
    vm.run("findmnt /nix; findmnt /etc/secureboot")
    print(vm.run("systemctl --failed --no-pager --no-legend; swapon --show; cat /proc/mdstat", check=False))
    logs = "journalctl -b -o cat --no-pager -n 25 -u $u"
    print(vm.run(f"for u in $(systemctl --failed --plain --no-legend | cut -d' ' -f1); do echo \"## $u\"; {logs}; done"))
    if not bringup:
        assert vm.run("cat /run/secrets-for-users/root-password-hash").startswith("$y$")
        for name, pool in vm.manifest["pools"].items():
            print(vm.run(f"zpool status {name}"))
            for dataset in pool["datasets"]:
                vm.run(f"findmnt --source {dataset}")


def main() -> None:
    parser = argparse.ArgumentParser(description=(__doc__ or "").strip().splitlines()[0])
    parser.add_argument("host", choices=sorted(DISKS))
    parser.add_argument("--dir", type=Path, default=Path.home() / ".cache/foxden-install-e2e", help="default: %(default)s")
    parser.add_argument("--memory", type=int, default=16, help="GB, default %(default)s")
    parser.add_argument("--cores", type=int, default=8, help="default %(default)s")
    parser.add_argument("--image", type=Path, help="the installer's UKI, instead of building it")
    parser.add_argument("--keep", action="store_true", help="keep the disk images")
    parser.add_argument("--resume", action="store_true", help="only the restore, with what an earlier run with --keep left")
    args = parser.parse_args()
    work = (args.dir / args.host).resolve()
    work.mkdir(parents=True, exist_ok=True)
    try:
        test(args.host, work, args.memory, args.cores, args.image, args.resume)
        print(f"\n{args.host}: all good")
    except (AssertionError, RuntimeError):
        traceback.print_exc()
        sys.exit(f"{args.host}: failed. Console: {work}/console.log")
    finally:
        if not args.keep:
            for path in (*work.glob("*.qcow2"), work / "usb.img"):
                path.unlink(missing_ok=True)


if __name__ == "__main__":
    main()
