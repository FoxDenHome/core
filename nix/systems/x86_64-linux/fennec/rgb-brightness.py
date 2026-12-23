"""One brightness for all of fennec's RGB, shown by Plasma as the keyboard backlight, and
the effects that follow the CPU's and GPU's heat in OpenRGB.

It makes an LED class device through uleds (rgb::kbd_backlight). UPower takes any LED
named *kbd_backlight* as a keyboard backlight, so Plasma gets a slider and the keyboard
brightness keys for it.

The level (0-255) is a gain on the calibrated colours, which keeps their relative
intensities. The default level is the dimmest calibrated peak (the brightest channel of
a colour), and there the colours are exactly as calibrated. Lower levels scale every
colour down by the same factor; higher ones scale them up until a colour's brightest
channel reaches 255, where that colour stays. At 255 everything is at full intensity.

- OpenRGB: the calibrated colours are the base profile's (LEDs and modes). They are
  scaled into another profile, which the SDK server is then told to load. OpenRGB's
  startup and resume profile is that one, so it comes back at the level by itself.
- OpenLinkHub: each device is set to its full-intensity colour, and its calibrated peak
  is given here (--openlinkhub-device ID=PEAK). The gain goes to its brightness slider
  (0-100 % of that colour). Its profiles are reset on every start, so the slider is
  checked again every few seconds.

The last level is kept in the state file and set again at startup.

The effects (purple, blue and white, in the brightness the base profile's colours give):

- --openrgb-nebula ZONE=HEAT[:R,G,B]: a zone of the mainboard, which only shows what it's sent, so
  a nebula with plasma pulses is drawn here, frame by frame. Heat makes it faster and the
  plasma brighter. It's OpenLinkHub's Temperature Nebula (openlinkhub-temperature-nebula.patch)
  for LEDs in a row. R,G,B are gains for LEDs whose channels aren't equally strong.
- --openrgb-warp-core CONTROLLER=HEAT: a Strimer Wireless cable in its Warp Core mode, an
  animation it stores and plays by itself (openrgb/lianli-sl-wireless.patch). Heat only
  sets its speed, which means sending it all again over a slow radio link: it's done in
  steps, and not often.

HEAT is cpu, gpu or system (the higher of the two).
"""

import argparse
import copy
import glob
import json
import math
import os
import select
import socket
import struct
import sys
import threading
import time
import urllib.request
from collections.abc import Callable
from dataclasses import dataclass
from typing import Any, TypedDict, TypeVar

T = TypeVar("T")

LED_MAX = 255
APPLY_INTERVAL = 0.25  # at most this often while the slider moves
CHECK_INTERVAL = 10.0

ORGB_GET_CONTROLLER_COUNT = 0
ORGB_GET_CONTROLLER_DATA = 1
ORGB_UPDATE_LEDS = 1050
ORGB_UPDATE_MODE = 1101
ORGB_LOAD_PROFILE = 152
ORGB_GET_ACTIVE_PROFILE = 156
ORGB_SET_CLIENT_NAME = 50

HEATS = ("cpu", "gpu", "system")
SENSOR_INTERVAL = 1.0
HEAT_SECONDS = 4.0  # how slowly the effects follow the sensors
FRAME_INTERVAL = 1 / 25
REFRESH_INTERVAL = 5.0  # an unchanged frame is sent again this often

WARP_CORE = "Warp Core"
WARP_CORE_STEP = 20  # the speed (0-100) changes by at least this much,
WARP_CORE_INTERVAL = 15.0  # and at most this often

# Full-intensity (red, green, blue), as in openlinkhub's temperature-nebula profile
Rgb = tuple[float, float, float]
BLACK: Rgb = (0, 0, 0)
NEBULA: Rgb = (128, 0, 255)
PLASMA: Rgb = (64, 16, 255)
CORE: Rgb = (240, 176, 255)


# The parts of an OpenRGB profile (JSON) this looks at; the rest is copied as it is
class OrgbMode(TypedDict, total=False):
    name: str
    speed: int
    colors: list[int]


class OrgbZone(TypedDict):
    name: str
    leds_count: int


class OrgbController(TypedDict, total=False):
    name: str
    colors: list[int]
    modes: list[OrgbMode]
    active_mode: int
    zones: list[OrgbZone]


class OrgbProfile(TypedDict, total=False):
    profile_name: str
    controllers: list[OrgbController]


class Args(argparse.Namespace):
    led_name: str
    state: str
    openrgb_base: str
    openrgb_profiles: str
    openrgb_profile: str
    openrgb_host: str
    openrgb_port: int
    openlinkhub_url: str
    openlinkhub_device: list[tuple[str, int]]
    openrgb_nebula: list[tuple[str, str, Rgb]]
    openrgb_warp_core: list[tuple[str, str]]


def log(msg: str) -> None:
    print(msg, file=sys.stderr, flush=True)


def peak(color: int) -> int:
    return max((color >> shift) & 0xFF for shift in (0, 8, 16))


def scale_color(color: int, gain: float) -> int:
    """Scales an OpenRGB colour (0x00BBGGRR) by gain, until its peak is 255. Lit
    channels stay lit above 0."""
    p = peak(color)
    if not p:
        return color
    factor = min(gain, 255 / p)
    out = 0
    for shift in (0, 8, 16):
        v = (color >> shift) & 0xFF
        if not v:
            continue
        s = min(255, round(v * factor))
        if gain and not s:
            s = 1
        out |= s << shift
    return out


def profile_peaks(profile: OrgbProfile) -> set[int]:
    """The peaks of the colours a profile shows: its LEDs and its active modes."""
    peaks: set[int] = set()
    for ctrl in profile.get("controllers", []):
        colors = list(ctrl.get("colors", []))
        modes = ctrl.get("modes", [])
        active = ctrl.get("active_mode", -1)
        if 0 <= active < len(modes):
            colors += modes[active].get("colors", [])
        peaks.update(peak(c) for c in colors)
    peaks.discard(0)
    return peaks


def scale_profile(
    base: OrgbProfile, gain: float, name: str, warp_core_speeds: dict[str, int]
) -> OrgbProfile:
    profile = copy.deepcopy(base)
    profile["profile_name"] = name
    for ctrl in profile.get("controllers", []):
        ctrl["colors"] = [scale_color(c, gain) for c in ctrl.get("colors", [])]
        speed = warp_core_speeds.get(ctrl.get("name", ""))
        for mode in ctrl.get("modes", []):
            if speed is not None and mode.get("name") == WARP_CORE:
                mode["speed"] = speed
            if "colors" in mode:
                mode["colors"] = [scale_color(c, gain) for c in mode["colors"]]
    return profile


def olh_slider(calibrated_peak: int, gain: float) -> int:
    """OpenLinkHub's brightness slider (% of the full-intensity colour) for a gain."""
    if not gain:
        return 0
    return max(1, min(100, round(calibrated_peak * gain * 100 / 255)))


class Reader:
    """Reads the SDK's binary structures."""

    def __init__(self, data: bytes) -> None:
        self.data = data
        self.pos = 0

    def ints(self, fmt: str) -> tuple[int, ...]:
        values: tuple[int, ...] = struct.unpack_from("<" + fmt, self.data, self.pos)
        self.pos += struct.calcsize("<" + fmt)
        return values

    def string(self) -> str:
        (size,) = self.ints("H")
        raw = self.data[self.pos : self.pos + size]
        self.pos += size
        return raw.rstrip(b"\0").decode(errors="replace")


@dataclass
class LiveMode:
    """A mode of a controller of the running server, in protocol version 0."""

    name: str
    head: tuple[int, ...]  # value, flags, speed min/max, colours min/max
    speed: int
    tail: tuple[int, ...]  # direction, colour mode
    colors: tuple[int, ...]

    def pack(self) -> bytes:
        name = self.name.encode() + b"\0"
        return (
            struct.pack("<H", len(name))
            + name
            + struct.pack("<9I", *self.head, self.speed, *self.tail)
            + struct.pack(f"<H{len(self.colors)}I", len(self.colors), *self.colors)
        )


@dataclass
class LiveController:
    index: int
    name: str
    active_mode: int
    modes: list[LiveMode]


def parse_controller(index: int, data: bytes) -> LiveController:
    r = Reader(data)
    r.ints("Ii")  # size, device type
    name = r.string()
    for _ in ("description", "version", "serial", "location"):
        r.string()
    mode_count, active_mode = r.ints("Hi")
    modes = []
    for _ in range(mode_count):
        mode_name = r.string()
        values = r.ints("9I")
        (color_count,) = r.ints("H")
        colors = r.ints(f"{color_count}I")
        modes.append(LiveMode(mode_name, values[:6], values[6], values[7:], colors))
    return LiveController(index, name, active_mode, modes)


class OpenRGB:
    """A minimal OpenRGB SDK client. It never sends a protocol version, so the server
    treats it as a v0 client and sends it nothing but replies."""

    def __init__(self, host: str, port: int) -> None:
        self.addr = (host, port)
        self.sock: socket.socket | None = None

    def close(self) -> None:
        if self.sock:
            self.sock.close()
        self.sock = None

    def _connect(self) -> None:
        if self.sock is None:
            self.sock = socket.create_connection(self.addr, timeout=5)
            self.sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
            self._send(ORGB_SET_CLIENT_NAME, b"rgb-brightness\0")

    def _send(self, pkt_id: int, data: bytes = b"", device: int = 0) -> None:
        assert self.sock is not None  # only called once _connect made it
        header = b"ORGB" + struct.pack("<III", device, pkt_id, len(data))
        self.sock.sendall(header + data)

    def _recv_exact(self, n: int) -> bytes:
        assert self.sock is not None  # only called once _connect made it
        buf = b""
        while len(buf) < n:
            chunk = self.sock.recv(n - len(buf))
            if not chunk:
                raise ConnectionError("OpenRGB closed the connection")
            buf += chunk
        return buf

    def _recv(self, want_id: int) -> bytes:
        while True:
            hdr = self._recv_exact(16)
            if hdr[:4] != b"ORGB":
                raise ConnectionError("bad OpenRGB packet")
            _, pkt_id, size = struct.unpack("<III", hdr[4:])
            data = self._recv_exact(size)
            if pkt_id == want_id:
                return data

    def _call(self, fn: Callable[[], T]) -> T:
        for attempt in (0, 1):
            try:
                self._connect()
                return fn()
            except OSError:
                self.close()
                if attempt:
                    raise
        raise AssertionError("unreachable: the second attempt returns or raises")

    def load_profile(self, name: str) -> None:
        self._call(lambda: self._send(ORGB_LOAD_PROFILE, name.encode() + b"\0"))

    def active_profile(self) -> str:
        def get() -> str:
            self._send(ORGB_GET_ACTIVE_PROFILE)
            return self._recv(ORGB_GET_ACTIVE_PROFILE).rstrip(b"\0").decode()

        return self._call(get)

    def controllers(self) -> list[LiveController]:
        def get() -> list[LiveController]:
            self._send(ORGB_GET_CONTROLLER_COUNT)
            (count,) = struct.unpack("<I", self._recv(ORGB_GET_CONTROLLER_COUNT)[:4])
            found = []
            for index in range(count):
                self._send(ORGB_GET_CONTROLLER_DATA, device=index)
                data = self._recv(ORGB_GET_CONTROLLER_DATA)
                found.append(parse_controller(index, data))
            return found

        return self._call(get)

    def update_leds(self, index: int, colors: list[int]) -> None:
        body = struct.pack(f"<H{len(colors)}I", len(colors), *colors)
        data = struct.pack("<I", len(body) + 4) + body
        self._call(lambda: self._send(ORGB_UPDATE_LEDS, data, index))

    def update_mode(self, index: int, mode_index: int, mode: LiveMode) -> None:
        body = struct.pack("<i", mode_index) + mode.pack()
        data = struct.pack("<I", len(body) + 4) + body
        self._call(lambda: self._send(ORGB_UPDATE_MODE, data, index))


class OpenLinkHub:
    def __init__(self, url: str, devices: dict[str, int]) -> None:
        self.url = url.rstrip("/")
        self.devices = devices  # id -> calibrated peak

    def _request(
        self, path: str, body: dict[str, object] | None = None
    ) -> dict[str, Any]:
        req = urllib.request.Request(self.url + path)
        if body is not None:
            req.data = json.dumps(body).encode()
            req.add_header("Content-Type", "application/json")
        with urllib.request.urlopen(req, timeout=5) as resp:
            data: dict[str, Any] = json.load(resp)  # OpenLinkHub answers with an object
            return data

    def slider(self, device: str) -> object:
        dev = self._request(f"/api/devices/{device}").get("device") or {}
        return (dev.get("DeviceProfile") or {}).get("BrightnessSlider")

    def set(self, device: str, brightness: int) -> None:
        resp = self._request(
            "/api/brightness/gradual", {"deviceId": device, "brightness": brightness}
        )
        if resp.get("status") != 1:
            raise RuntimeError(resp.get("message"))


def lerp(a: float, b: float, amount: float) -> float:
    return a + (b - a) * amount


def mix(a: Rgb, b: Rgb, amount: float) -> Rgb:
    return (
        lerp(a[0], b[0], amount),
        lerp(a[1], b[1], amount),
        lerp(a[2], b[2], amount),
    )


def wave(turns: float) -> float:
    return 0.5 + 0.5 * math.sin(turns * math.tau)


def plasma_pulse(since: float) -> float:
    """How bright a pulse is by the time since its front passed, in turns."""
    phase = since % 1
    rise = max(0.0, (phase - 0.85) / 0.15)
    return max(math.exp(-6 * phase), rise * rise)


class Heat:
    """How hot something is (0-1), and the effects' motion, which follows it. The motion
    adds up over time, so it never jumps when the heat changes."""

    def __init__(self) -> None:
        self.target = 0.0
        self.level: float | None = None
        self.drift = 0.0
        self.pulse = 0.0

    def advance(self, dt: float) -> float:
        dt = min(dt, 1.0)  # the frames stop while the system sleeps
        if self.level is None:
            self.level = self.target
        self.level += (self.target - self.level) * (1 - math.exp(-dt / HEAT_SECONDS))
        self.drift = (self.drift + dt * lerp(0.04, 0.25, self.level)) % 1
        self.pulse = (self.pulse + dt * lerp(0.15, 0.9, self.level)) % 1
        return self.level


def nebula_colors(
    heat: Heat, count: int, peak_value: float, gains: Rgb = (1, 1, 1)
) -> list[int]:
    level = heat.level or 0.0
    strength = lerp(0.35, 1, level)
    colors = []
    # Where the gains leave a channel only a few steps, rounding would change the hue: each
    # LED makes up for the rounding of the one before
    errors = [0.0, 0.0, 0.0]
    for led in range(count):
        pos = led / count
        drift = 0.6 * wave(pos + heat.drift) + 0.4 * wave(2 * (pos - heat.drift))
        color = mix(NEBULA, PLASMA, drift * lerp(0.35, 0.85, level))
        color = mix(BLACK, color, 0.25 + 0.3 * drift)
        pulse = plasma_pulse(heat.pulse - pos)
        color = mix(color, PLASMA, 0.8 * pulse * strength)
        color = mix(color, CORE, pulse * pulse * strength)
        packed = 0
        for i in range(3):
            exact = color[i] * gains[i] * peak_value / 255 + errors[i]
            value = max(0, min(255, round(exact)))
            errors[i] = exact - value
            packed |= value << (8 * i)
        colors.append(packed)
    return colors


def read_int(path: str) -> int:
    with open(path) as f:
        return int(f.read())


def hwmon(name: str) -> str:
    for path in glob.glob("/sys/class/hwmon/hwmon*"):
        with open(os.path.join(path, "name")) as f:
            if f.read().strip() == name:
                return path
    raise FileNotFoundError(f"no hwmon device {name}")


def between(value: float, low: float, high: float) -> float:
    return max(0.0, min(1.0, (value - low) / (high - low)))


def cpu_heat() -> float:
    # Tctl, in the range OpenLinkHub's hub profile has for the pump
    return between(read_int(hwmon("k10temp") + "/temp1_input") / 1000, 45, 90)


def gpu_heat() -> float:
    path = hwmon("amdgpu")
    load = read_int(path + "/device/gpu_busy_percent") / 100
    return max(load, between(read_int(path + "/temp1_input") / 1000, 55, 90))


class Effects(threading.Thread):
    """Draws the nebulas and sets the warp cores' speeds, over a connection of its own."""

    def __init__(
        self, args: Args, base: OrgbProfile, gain: Callable[[], float]
    ) -> None:
        super().__init__(name="effects", daemon=True)
        self.gain = gain
        self.openrgb = OpenRGB(args.openrgb_host, args.openrgb_port)
        self.nebulas = {zone: (h, gains) for zone, h, gains in args.openrgb_nebula}
        self.warp_cores = dict(args.openrgb_warp_core)
        self.warp_core_speeds = dict.fromkeys(self.warp_cores, 0)
        self.speed_changed = dict.fromkeys(self.warp_cores, -math.inf)
        self.heats = {name: Heat() for name in HEATS}
        self.boards = [
            c
            for c in base.get("controllers", [])
            if any(z["name"] in self.nebulas for z in c.get("zones", []))
        ]
        self.indexes: dict[str, int] = {}
        self.sent: dict[str, tuple[float, list[int]]] = {}
        self.errors: dict[str, str] = {}

    def report(self, what: str, error: str) -> None:
        """Logs an error when it starts, not every time it's hit."""
        if self.errors.get(what, "") != error:
            self.errors[what] = error
            log(f"{what}: {error or 'fine again'}")

    def read_sensors(self) -> None:
        for name, read in (("cpu", cpu_heat), ("gpu", gpu_heat)):
            try:
                self.heats[name].target = read()
                self.report(f"{name} heat", "")
            except (OSError, ValueError) as e:
                self.heats[name].target = 0.0
                self.report(f"{name} heat", str(e))
        self.heats["system"].target = max(
            self.heats["cpu"].target, self.heats["gpu"].target
        )

    def draw(self, board: OrgbController, now: float) -> None:
        name = board.get("name", "")
        if name not in self.indexes:
            return
        gain = self.gain()
        base = board.get("colors", [])
        colors: list[int] = []
        for zone in board.get("zones", []):
            zone_base = base[len(colors) : len(colors) + zone["leds_count"]]
            nebula = self.nebulas.get(zone["name"])
            if nebula is None:
                colors += [scale_color(c, gain) for c in zone_base]
            else:
                heat, gains = nebula
                peak_value = min(255.0, max(map(peak, zone_base), default=0) * gain)
                colors += nebula_colors(
                    self.heats[heat], len(zone_base), peak_value, gains
                )
        sent_at, sent = self.sent.get(name, (-math.inf, []))
        if colors != sent or now >= sent_at + REFRESH_INTERVAL:
            self.openrgb.update_leds(self.indexes[name], colors)
            self.sent[name] = (now, colors)

    def pick_speeds(self, now: float) -> bool:
        """The speeds for the current heat; whether any changed."""
        changed = False
        for name, heat in self.warp_cores.items():
            wanted = (self.heats[heat].level or 0.0) * 100
            speed = round(wanted / WARP_CORE_STEP) * WARP_CORE_STEP
            # Not back and forth at the edge between two steps
            far = abs(wanted - self.warp_core_speeds[name]) >= WARP_CORE_STEP * 0.75
            if far and now >= self.speed_changed[name] + WARP_CORE_INTERVAL:
                self.warp_core_speeds[name] = speed
                self.speed_changed[name] = now
                changed = True
        return changed

    def sync(self) -> None:
        """Finds the controllers, and sets the speeds that differ: those just changed, and
        those a loaded profile or a restart of OpenRGB reset."""
        controllers = self.openrgb.controllers()
        self.indexes = {c.name: c.index for c in controllers}
        for c in controllers:
            speed = self.warp_core_speeds.get(c.name)
            if speed is None or not 0 <= c.active_mode < len(c.modes):
                continue
            mode = c.modes[c.active_mode]
            if mode.name == WARP_CORE and mode.speed != speed:
                mode.speed = speed
                self.openrgb.update_mode(c.index, c.active_mode, mode)
                log(f"{c.name}: warp core speed {speed}")

    def run(self) -> None:
        last = time.monotonic()
        next_sensors = next_sync = 0.0
        while True:
            now = time.monotonic()
            if now >= next_sensors:
                next_sensors = now + SENSOR_INTERVAL
                self.read_sensors()
            for heat in self.heats.values():
                heat.advance(now - last)
            last = now
            try:
                if self.pick_speeds(now) or now >= next_sync:
                    next_sync = now + CHECK_INTERVAL
                    self.sync()
                for board in self.boards:
                    self.draw(board, now)
                self.report("effects", "")
            except (OSError, struct.error) as e:
                self.openrgb.close()
                self.indexes.clear()
                next_sync = now + CHECK_INTERVAL
                self.report("effects", str(e))
            time.sleep(max(0.0, now + FRAME_INTERVAL - time.monotonic()))


class Daemon:
    def __init__(self, args: Args) -> None:
        self.args = args
        with open(args.openrgb_base) as f:
            self.base: OrgbProfile = json.load(f)
        self.openrgb = OpenRGB(args.openrgb_host, args.openrgb_port)
        self.olh = OpenLinkHub(args.openlinkhub_url, dict(args.openlinkhub_device))
        self.default = min(profile_peaks(self.base) | set(self.olh.devices.values()))
        self.brightness = self.load_state()
        self.applied: dict[str, int | None] = {"openrgb": None, "openlinkhub": None}
        self.failed: set[str] = set()  # retried after the next check, not on every tick
        self.last_apply = 0.0
        self.last_check = 0.0
        self.effects = Effects(args, self.base, self.gain)

    def load_state(self) -> int:
        try:
            with open(self.args.state) as f:
                return max(0, min(LED_MAX, int(f.read().strip())))
        except (OSError, ValueError):
            return self.default

    def save_state(self) -> None:
        tmp = self.args.state + ".tmp"
        with open(tmp, "w") as f:
            f.write(f"{self.brightness}\n")
        os.replace(tmp, self.args.state)

    def apply_openrgb(self) -> None:
        name = self.args.openrgb_profile
        path = os.path.join(self.args.openrgb_profiles, name + ".json")
        tmp = path + ".tmp"
        with open(tmp, "w") as f:
            speeds = self.effects.warp_core_speeds
            json.dump(scale_profile(self.base, self.gain(), name, speeds), f, indent=4)
        os.replace(tmp, path)
        self.openrgb.load_profile(name)

    def apply_openlinkhub(self) -> None:
        for device, calibrated in self.olh.devices.items():
            self.olh.set(device, olh_slider(calibrated, self.gain()))

    def gain(self) -> float:
        return self.brightness / self.default

    def pending(self) -> bool:
        return any(
            v != self.brightness and k not in self.failed
            for k, v in self.applied.items()
        )

    def apply(self) -> None:
        self.last_apply = time.monotonic()
        for target, fn in (
            ("openrgb", self.apply_openrgb),
            ("openlinkhub", self.apply_openlinkhub),
        ):
            if self.applied[target] == self.brightness or target in self.failed:
                continue
            try:
                fn()
                self.applied[target] = self.brightness
                log(f"{target}: level {self.brightness} (gain {self.gain():.2f})")
            except Exception as e:  # noqa: BLE001 - retried after the next check
                self.failed.add(target)
                log(f"{target}: {e}")
        self.save_state()

    def check(self) -> None:
        """Notices targets that lost our brightness (restarts, another profile loaded)."""
        self.last_check = time.monotonic()
        self.failed.clear()
        try:
            if self.openrgb.active_profile() != self.args.openrgb_profile:
                self.applied["openrgb"] = None
        except Exception as e:  # noqa: BLE001
            log(f"openrgb: {e}")
            self.applied["openrgb"] = None
        try:
            for device, calibrated in self.olh.devices.items():
                if self.olh.slider(device) != olh_slider(calibrated, self.gain()):
                    self.applied["openlinkhub"] = None
        except Exception as e:  # noqa: BLE001
            log(f"openlinkhub: {e}")
            self.applied["openlinkhub"] = None

    def run(self) -> None:
        led = self.args.led_name
        fd = os.open("/dev/uleds", os.O_RDWR)
        os.write(fd, struct.pack("64si", led.encode(), LED_MAX))
        with open(f"/sys/class/leds/{led}/brightness", "w") as f:
            f.write(str(self.brightness))
        notify("READY=1")
        self.effects.start()

        while True:
            now = time.monotonic()
            timeout = self.last_check + CHECK_INTERVAL - now
            if self.pending():
                timeout = min(timeout, self.last_apply + APPLY_INTERVAL - now)
            readable, _, _ = select.select([fd], [], [], max(0.0, timeout))
            if readable:
                value: int
                (value,) = struct.unpack("i", os.read(fd, 4))
                self.brightness = max(0, min(LED_MAX, value))
            now = time.monotonic()
            if now >= self.last_check + CHECK_INTERVAL:
                self.check()
            if now >= self.last_apply + APPLY_INTERVAL and self.pending():
                self.apply()


def notify(msg: str) -> None:
    addr = os.environ.get("NOTIFY_SOCKET")
    if not addr:
        return
    if addr.startswith("@"):
        addr = "\0" + addr[1:]
    with socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as s:
        s.sendto(msg.encode(), addr)


def olh_device(arg: str) -> tuple[str, int]:
    device, _, value = arg.partition("=")
    calibrated = int(value)
    if not 0 < calibrated <= 255:
        raise ValueError(arg)
    return device, calibrated


def heat_target(arg: str) -> tuple[str, str]:
    name, _, heat = arg.rpartition("=")
    if not name or heat not in HEATS:
        raise ValueError(arg)
    return name, heat


def nebula_target(arg: str) -> tuple[str, str, Rgb]:
    target, _, gains = arg.partition(":")
    zone, heat = heat_target(target)
    if not gains:
        return zone, heat, (1, 1, 1)
    red, green, blue = map(float, gains.split(","))
    return zone, heat, (red, green, blue)


def main() -> None:
    p = argparse.ArgumentParser(description=(__doc__ or "").splitlines()[0])
    p.add_argument("--led-name", default="rgb::kbd_backlight")
    p.add_argument("--state", required=True)
    p.add_argument("--openrgb-base", required=True, help="profile JSON to scale")
    p.add_argument("--openrgb-profiles", required=True, help="OpenRGB profile dir")
    p.add_argument("--openrgb-profile", default="Brightness")
    p.add_argument("--openrgb-host", default="127.0.0.1")
    p.add_argument("--openrgb-port", type=int, default=6742)
    p.add_argument("--openlinkhub-url", default="http://127.0.0.1:27003")
    p.add_argument(
        "--openlinkhub-device",
        action="append",
        default=[],
        type=olh_device,
        metavar="ID=PEAK",
        help="device and the peak (0-255) its full-intensity colour is calibrated to",
    )
    p.add_argument(
        "--openrgb-nebula",
        action="append",
        default=[],
        type=nebula_target,
        metavar="ZONE=HEAT[:R,G,B]",
        help="mainboard zone to draw a nebula on, the heat it follows, and channel gains",
    )
    p.add_argument(
        "--openrgb-warp-core",
        action="append",
        default=[],
        type=heat_target,
        metavar="CONTROLLER=HEAT",
        help="Strimer Wireless cable whose Warp Core speed follows a heat",
    )
    Daemon(p.parse_args(namespace=Args())).run()


if __name__ == "__main__":
    main()
