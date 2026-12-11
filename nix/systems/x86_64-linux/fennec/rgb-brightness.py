"""One brightness for all of fennec's RGB, shown by Plasma as the keyboard backlight.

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
"""

import argparse
import copy
import json
import os
import select
import socket
import struct
import sys
import time
import urllib.request

LED_MAX = 255
APPLY_INTERVAL = 0.25  # at most this often while the slider moves
CHECK_INTERVAL = 10.0

ORGB_LOAD_PROFILE = 152
ORGB_GET_ACTIVE_PROFILE = 156
ORGB_SET_CLIENT_NAME = 50


def log(msg):
    print(msg, file=sys.stderr, flush=True)


def peak(color):
    return max((color >> shift) & 0xFF for shift in (0, 8, 16))


def scale_color(color, gain):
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


def profile_peaks(profile):
    """The peaks of the colours a profile shows: its LEDs and its active modes."""
    peaks = set()
    for ctrl in profile.get("controllers", []):
        colors = list(ctrl.get("colors", []))
        modes = ctrl.get("modes", [])
        active = ctrl.get("active_mode", -1)
        if 0 <= active < len(modes):
            colors += modes[active].get("colors", [])
        peaks.update(peak(c) for c in colors)
    peaks.discard(0)
    return peaks


def scale_profile(base, gain, name):
    profile = copy.deepcopy(base)
    profile["profile_name"] = name
    for ctrl in profile.get("controllers", []):
        ctrl["colors"] = [scale_color(c, gain) for c in ctrl.get("colors", [])]
        for mode in ctrl.get("modes", []):
            if "colors" in mode:
                mode["colors"] = [scale_color(c, gain) for c in mode["colors"]]
    return profile


def olh_slider(calibrated_peak, gain):
    """OpenLinkHub's brightness slider (% of the full-intensity colour) for a gain."""
    if not gain:
        return 0
    return max(1, min(100, round(calibrated_peak * gain * 100 / 255)))


class OpenRGB:
    """A minimal OpenRGB SDK client. It never sends a protocol version, so the server
    treats it as a v0 client and sends it nothing but replies."""

    def __init__(self, host, port):
        self.addr = (host, port)
        self.sock = None

    def close(self):
        if self.sock:
            self.sock.close()
        self.sock = None

    def _connect(self):
        if self.sock is None:
            self.sock = socket.create_connection(self.addr, timeout=5)
            self._send(ORGB_SET_CLIENT_NAME, b"rgb-brightness\0")

    def _send(self, pkt_id, data=b""):
        self.sock.sendall(b"ORGB" + struct.pack("<III", 0, pkt_id, len(data)) + data)

    def _recv_exact(self, n):
        buf = b""
        while len(buf) < n:
            chunk = self.sock.recv(n - len(buf))
            if not chunk:
                raise ConnectionError("OpenRGB closed the connection")
            buf += chunk
        return buf

    def _recv(self, want_id):
        while True:
            hdr = self._recv_exact(16)
            if hdr[:4] != b"ORGB":
                raise ConnectionError("bad OpenRGB packet")
            _, pkt_id, size = struct.unpack("<III", hdr[4:])
            data = self._recv_exact(size)
            if pkt_id == want_id:
                return data

    def _call(self, fn):
        for attempt in (0, 1):
            try:
                self._connect()
                return fn()
            except OSError:
                self.close()
                if attempt:
                    raise

    def load_profile(self, name):
        self._call(lambda: self._send(ORGB_LOAD_PROFILE, name.encode() + b"\0"))

    def active_profile(self):
        def get():
            self._send(ORGB_GET_ACTIVE_PROFILE)
            return self._recv(ORGB_GET_ACTIVE_PROFILE).rstrip(b"\0").decode()

        return self._call(get)


class OpenLinkHub:
    def __init__(self, url, devices):
        self.url = url.rstrip("/")
        self.devices = devices  # id -> calibrated peak

    def _request(self, path, body=None):
        req = urllib.request.Request(self.url + path)
        if body is not None:
            req.data = json.dumps(body).encode()
            req.add_header("Content-Type", "application/json")
        with urllib.request.urlopen(req, timeout=5) as resp:
            return json.load(resp)

    def slider(self, device):
        dev = self._request(f"/api/devices/{device}").get("device") or {}
        return (dev.get("DeviceProfile") or {}).get("BrightnessSlider")

    def set(self, device, brightness):
        resp = self._request(
            "/api/brightness/gradual", {"deviceId": device, "brightness": brightness}
        )
        if resp.get("status") != 1:
            raise RuntimeError(resp.get("message"))


class Daemon:
    def __init__(self, args):
        self.args = args
        with open(args.openrgb_base) as f:
            self.base = json.load(f)
        self.openrgb = OpenRGB(args.openrgb_host, args.openrgb_port)
        self.olh = OpenLinkHub(args.openlinkhub_url, dict(args.openlinkhub_device))
        self.default = min(profile_peaks(self.base) | set(self.olh.devices.values()))
        self.brightness = self.load_state()
        self.applied = {"openrgb": None, "openlinkhub": None}
        self.failed = set()  # retried after the next check, not on every tick
        self.last_apply = 0.0
        self.last_check = 0.0

    def load_state(self):
        try:
            with open(self.args.state) as f:
                return max(0, min(LED_MAX, int(f.read().strip())))
        except (OSError, ValueError):
            return self.default

    def save_state(self):
        tmp = self.args.state + ".tmp"
        with open(tmp, "w") as f:
            f.write(f"{self.brightness}\n")
        os.replace(tmp, self.args.state)

    def apply_openrgb(self):
        name = self.args.openrgb_profile
        path = os.path.join(self.args.openrgb_profiles, name + ".json")
        tmp = path + ".tmp"
        with open(tmp, "w") as f:
            json.dump(scale_profile(self.base, self.gain(), name), f, indent=4)
        os.replace(tmp, path)
        self.openrgb.load_profile(name)

    def apply_openlinkhub(self):
        for device, calibrated in self.olh.devices.items():
            self.olh.set(device, olh_slider(calibrated, self.gain()))

    def gain(self):
        return self.brightness / self.default

    def pending(self):
        return any(
            v != self.brightness and k not in self.failed
            for k, v in self.applied.items()
        )

    def apply(self):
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

    def check(self):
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

    def run(self):
        led = self.args.led_name
        fd = os.open("/dev/uleds", os.O_RDWR)
        os.write(fd, struct.pack("64si", led.encode(), LED_MAX))
        with open(f"/sys/class/leds/{led}/brightness", "w") as f:
            f.write(str(self.brightness))
        notify("READY=1")

        while True:
            now = time.monotonic()
            timeout = self.last_check + CHECK_INTERVAL - now
            if self.pending():
                timeout = min(timeout, self.last_apply + APPLY_INTERVAL - now)
            readable, _, _ = select.select([fd], [], [], max(0.0, timeout))
            if readable:
                (value,) = struct.unpack("i", os.read(fd, 4))
                self.brightness = max(0, min(LED_MAX, value))
            now = time.monotonic()
            if now >= self.last_check + CHECK_INTERVAL:
                self.check()
            if now >= self.last_apply + APPLY_INTERVAL and self.pending():
                self.apply()


def notify(msg):
    addr = os.environ.get("NOTIFY_SOCKET")
    if not addr:
        return
    if addr.startswith("@"):
        addr = "\0" + addr[1:]
    with socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as s:
        s.sendto(msg.encode(), addr)


def olh_device(arg):
    device, _, calibrated = arg.partition("=")
    calibrated = int(calibrated)
    if not 0 < calibrated <= 255:
        raise ValueError(arg)
    return device, calibrated


def main():
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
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
    Daemon(p.parse_args()).run()


if __name__ == "__main__":
    main()
