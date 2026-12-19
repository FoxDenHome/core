"""Listen for Plasma's "Decrease Screen Brightness" shortcut and turn the screen
off on a double-tap while already at minimum brightness.

The key stays bound to Plasma's own action (so holding it still works); this
only watches the kglobalaccel "pressed" signal, which isn't sent for key repeats."""

import time

from gi.repository import Gio, GLib

WINDOW_S = 0.4  # max gap between the two taps
SETTLE_MS = 150  # time to let powerdevil apply the step before checking
ACTION = "Decrease Screen Brightness"

bus = Gio.bus_get_sync(Gio.BusType.SESSION)


def get_brightness() -> int | None:
    try:
        r = bus.call_sync(
            "org.kde.ScreenBrightness",
            "/org/kde/ScreenBrightness/display0",
            "org.freedesktop.DBus.Properties",
            "Get",
            GLib.Variant("(ss)", ("org.kde.ScreenBrightness.Display", "Brightness")),
            GLib.VariantType("(v)"),
            Gio.DBusCallFlags.NONE,
            1000,
            None,
        )
        brightness: int = r.unpack()[0]  # the property is an int32
        return brightness
    except GLib.Error:
        return None


def invoke(name: str) -> None:
    bus.call(
        "org.kde.kglobalaccel",
        "/component/org_kde_powerdevil",
        "org.kde.kglobalaccel.Component",
        "invokeShortcut",
        GLib.Variant("(s)", (name,)),
        None,
        Gio.DBusCallFlags.NONE,
        -1,
        None,
        None,
    )


last_b: int | None = get_brightness()  # brightness as of the last observation
last_press: tuple[float, bool] = (0.0, False)  # (time, was_at_min)


def on_brightness_changed(
    _c: Gio.DBusConnection,
    _s: str | None,
    _p: str,
    _i: str,
    _sig: str,
    params: GLib.Variant,
) -> None:
    global last_b
    _iface, changed, _inv = params.unpack()
    if "Brightness" in changed:
        last_b = changed["Brightness"]


def on_pressed(
    _c: Gio.DBusConnection,
    _s: str | None,
    _p: str,
    _i: str,
    _sig: str,
    params: GLib.Variant,
) -> None:
    _comp, shortcut, _ts = params.unpack()
    if shortcut != ACTION:
        return
    now, before = time.monotonic(), last_b

    def check() -> bool:
        global last_b, last_press
        after = get_brightness()
        at_min = after is not None and after == before
        last_b = after
        prev_t, prev_min = last_press
        if at_min and prev_min and now - prev_t < WINDOW_S:
            last_press = (0.0, False)
            invoke("Turn Off Screen")
        else:
            last_press = (now, at_min)
        return False

    GLib.timeout_add(SETTLE_MS, check)


bus.signal_subscribe(
    None,
    "org.kde.kglobalaccel.Component",
    "globalShortcutPressed",
    "/component/org_kde_powerdevil",
    None,
    Gio.DBusSignalFlags.NONE,
    on_pressed,
)
bus.signal_subscribe(
    None,
    "org.freedesktop.DBus.Properties",
    "PropertiesChanged",
    "/org/kde/ScreenBrightness/display0",
    None,
    Gio.DBusSignalFlags.NONE,
    on_brightness_changed,
)
GLib.MainLoop().run()
