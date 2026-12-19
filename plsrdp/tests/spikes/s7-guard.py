# The seat guard prototype for spike S7 (s7-seat-guard.nix, s7-seat-session.nix).
import fcntl
import os
import select
import struct
import subprocess
import sys
import termios
import time

import pam

VT_OPENQRY, VT_GETSTATE, VT_ACTIVATE, VT_WAITACTIVE = 0x5600, 0x5603, 0x5606, 0x5607
VT_LOCKSWITCH, VT_UNLOCKSWITCH = 0x560B, 0x560C
LOGINCTL = "/run/current-system/sw/bin/loginctl"

user, sid = sys.argv[1], sys.argv[2]
adopt = "--adopt" in sys.argv

def log(msg: str) -> None:
    print(f"guard: {msg}", file=sys.stderr, flush=True)

tty0 = os.open("/dev/tty0", os.O_RDWR | os.O_NOCTTY)

def fg() -> int:
    active: int = struct.unpack("HHH", fcntl.ioctl(tty0, VT_GETSTATE, b"\0" * 6))[0]
    return active

def session_alive() -> bool:
    r = subprocess.run([LOGINCTL, "show-session", sid, "-p", "State", "--value"], check=False, capture_output=True, text=True)
    return r.returncode == 0 and r.stdout.strip() not in ("", "closing")

n: int
if adopt:
    n = fg()
else:
    n = struct.unpack("i", fcntl.ioctl(tty0, VT_OPENQRY, b"\0" * 4))[0]
fd = os.open(f"/dev/tty{n}", os.O_RDWR | os.O_NOCTTY)
if not adopt:
    fcntl.ioctl(fd, VT_ACTIVATE, n)
    fcntl.ioctl(fd, VT_WAITACTIVE, n)
fcntl.ioctl(fd, VT_LOCKSWITCH)
if fg() != n:
    log(f"lost the race: VT {fg()} is active, not {n}")
    fcntl.ioctl(fd, VT_UNLOCKSWITCH)
    sys.exit(1)
log(f"holding VT {n}, switching locked")

def out(s: str) -> None:
    os.write(fd, s.encode())

attrs = termios.tcgetattr(fd)
attrs[3] &= ~termios.ECHO
attrs[3] |= termios.ICANON
termios.tcsetattr(fd, termios.TCSANOW, attrs)
termios.tcflush(fd, termios.TCIFLUSH)

def prompt() -> None:
    out(f"\033[2J\033[H\n  GUARD: {user}'s session is in use remotely.\n\n  Password for {user}: ")

prompt()
while True:
    r = select.select([fd], [], [], 1.0)[0]
    if not session_alive():
        log("session is gone; unlocking")
        fcntl.ioctl(fd, VT_UNLOCKSWITCH)
        sys.exit(0)
    if not r:
        continue
    pw = os.read(fd, 1024).decode(errors="replace").rstrip("\n")
    if pam.pam().authenticate(user, pw, service="login"):
        log("password ok; handing the seat back")
        fcntl.ioctl(fd, VT_UNLOCKSWITCH)
        subprocess.run([LOGINCTL, "activate", sid], check=True)
        for _ in range(50):
            if fg() != n:
                break
            time.sleep(0.1)
        log(f"VT {fg()} active now")
        sys.exit(0)
    log("wrong password")
    out("\n  Wrong password.\n")
    time.sleep(2)
    prompt()
