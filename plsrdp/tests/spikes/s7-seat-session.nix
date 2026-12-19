# Spike S7, part 2 (docs/spikes/S7.md): a Plasma session started on the seat for a remote
# login, so it can be brought onto the monitors later. KWin cannot start off screen (it
# needs DRM master once, see S7.md), so the session starts on screen with KWin locked
# from its first frame (--lockscreen), then the guard takes the seat and the session is
# unlocked for the remote user.
# Build with: nix build ./nix#plsrdp.spikes.s7-seat-session -L ; artifacts land in ./result.
{ pkgs, lib, ... }:
let
  python = pkgs.python3.withPackages (p: [ p.python-pam ]);

  guard = pkgs.writeScript "spike-seat-guard" (
    "#!${python}/bin/python3\n" + builtins.readFile ./s7-guard.py
  );

  kwinLauncher = pkgs.writeShellScript "spike-kwin-launch" ''
    export PATH="/run/wrappers/bin:/run/current-system/sw/bin:$PATH"
    if [ "$USER" = bob ]; then
      exec ${pkgs.kdePackages.kwin}/bin/kwin_wayland_wrapper --xwayland --lockscreen
    fi
    exec ${pkgs.kdePackages.kwin}/bin/kwin_wayland_wrapper --xwayland
  '';

  sessionStart = pkgs.writeShellScript "spike-session-start" ''
    unset DISPLAY WAYLAND_DISPLAY
    export XDG_CURRENT_DESKTOP=KDE XDG_SESSION_DESKTOP=KDE
    exec ${pkgs.kdePackages.plasma-workspace}/libexec/plasma-dbus-run-session-if-needed \
      ${pkgs.kdePackages.plasma-workspace}/bin/startplasma-wayland >/tmp/startplasma-$USER.log 2>&1
  '';
in
{
  name = "spike-s7-seat-session";
  globalTimeout = 1200;

  nodes.server =
    { lib, ... }:
    {
      imports = [ ../common.nix ];
      services.plsrdp.enable = lib.mkForce false;
      services.displayManager = {
        sddm.enable = true;
        sddm.wayland.enable = true;
        defaultSession = "plasma";
      };
      systemd.user.services.plasma-kwin_wayland = {
        overrideStrategy = "asDropin";
        serviceConfig.ExecStart = [
          ""
          "${kwinLauncher}"
        ];
      };
      environment.loginShellInit = ''
        if [ "$(tty)" = /dev/tty5 ] && [ "$USER" = bob ]; then exec ${sessionStart}; fi
      '';
      virtualisation.qemu.options = [ "-vga none -device virtio-gpu-pci" ];
      virtualisation.memorySize = 6144;
      environment.systemPackages = [
        pkgs.kbd
        pkgs.wayland-utils
        pkgs.kdePackages.libkscreen
      ];
    };

  testScript = builtins.readFile ../lib.py + ''
    def bob_session():
        for s in user_sessions(server, "bob"):
            p = session_props(server, s["session"])
            if p["State"] != "closing":
                return s["session"]
        return None

    def prop(sid, p):
        return server.succeed(f"loginctl show-session {sid} -p {p} --value").strip()

    def fgconsole():
        return int(server.succeed("fgconsole").strip())

    def kwin_log():
        uid = server.succeed("id -u bob").strip()
        return server.execute(f"journalctl -b _UID={uid} -o cat | grep -iE 'kwin|drm|output|egl' | tail -60")[1]

    try:
        with subtest("the greeter is on screen"):
            retry(lambda _: any(x["class"] == "greeter" for x in sessions(server)), timeout_seconds=120)
            greeter_vt = fgconsole()
            server.sleep(5)
            server.screenshot("1-greeter")

        with subtest("bob's Plasma starts on VT 5, on screen and locked"):
            server.succeed("XDG_SESSION_TYPE=wayland openvt -c 5 -s -- login -p -f bob")
            retry(lambda _: bob_session() is not None, timeout_seconds=60)
            sid = bob_session()
            server.log(f"bob: {session_props(server, sid)} seat={prop(sid, 'Seat')} vt={prop(sid, 'VTNr')}")
            assert prop(sid, "Seat") == "seat0" and prop(sid, "VTNr") == "5"
            server.wait_until_succeeds("pgrep -u bob -f kscreenlocker_greet", timeout=120)
            server.sleep(3)
            server.screenshot("1a-locker-started")
            server.log(f"locked hint: {prop(sid, 'LockedHint')}")
            server.log(f"locked: active={prop(sid, 'Active')} vt={fgconsole()} (greeter was on {greeter_vt})")
            server.sleep(3)
            server.screenshot("1b-locked")
            server.wait_until_succeeds("pgrep -u bob -f bin/plasmashell", timeout=180)
            server.sleep(30)
            server.succeed("pgrep -u bob kwin_wayland")
            server.log(kwin_log())
            server.log(server.execute("cat /tmp/startplasma-bob.log | tail -40")[1])
            server.log("outputs while inactive:\n" + in_session(server, "bob", "kscreen-doctor -o 2>&1 || true"))
            server.log("wayland-info:\n" + in_session(server, "bob", "wayland-info 2>&1 | grep -A3 -E 'wl_output|kde_output_device' || true"))
            server.screenshot("1c-still-locked")

        with subtest("the guard takes the seat from the greeter, bob's password brings bob's session up"):
            server.succeed(f"systemd-run --unit=guard --property=Type=exec ${guard} bob {sid}")
            server.wait_until_succeeds("journalctl -b -u guard.service -o cat | grep -q 'holding VT'", timeout=30)
            guard_vt = fgconsole()
            assert prop(sid, "Active") == "no"
            server.succeed(f"loginctl unlock-session {sid}")
            server.wait_until_succeeds(f"loginctl show-session {sid} -p LockedHint --value | grep -qx no", timeout=30)
            server.sleep(2)
            server.screenshot("2-guard")
            server.send_key("ctrl-alt-f5")
            server.sleep(2)
            assert fgconsole() == guard_vt
            server.send_chars("bobpw\n")
            server.wait_until_succeeds("journalctl -b -u guard.service -o cat | grep -q 'handing the seat back'", timeout=30)
            retry(lambda _: prop(sid, "Active") == "yes", timeout_seconds=30)
            assert fgconsole() == 5
            server.sleep(10)
            server.succeed("pgrep -u bob kwin_wayland")
            server.screenshot("3-bob-on-screen")
            server.log("outputs on screen:\n" + in_session(server, "bob", "kscreen-doctor -o 2>&1 || true"))
            server.log(kwin_log())
    finally:
        collect(server)
  '';
}
