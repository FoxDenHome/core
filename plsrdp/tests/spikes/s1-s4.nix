# Spikes S1–S4: hands-on proof in a VM. Not part of `nix flake check`.
# Build with: nix build .#spikes.s1-s4 -L ; artifacts land in ./result.
{ pkgs, lib, ... }:
let
  kwin = pkgs.kdePackages.kwin;

  # Replacement ExecStart for plasma-kwin_wayland.service: virtual backend only for plsrdp sessions.
  kwinLauncher = pkgs.writeShellScript "plsrdp-kwin-launch" ''
    # Declaring this unit in NixOS gives it NixOS's minimal default PATH, but kwin_wayland_wrapper
    # spawns "kwin_wayland" via PATH (and fails silently if it is missing). /run/wrappers/bin
    # first keeps KWin's cap_sys_nice wrapper.
    export PATH="/run/wrappers/bin:/run/current-system/sw/bin:$PATH"
    if [ -n "''${PLSRDP_SESSION:-}" ]; then
      exec ${kwin}/bin/kwin_wayland_wrapper --xwayland --virtual \
        --width "''${PLSRDP_WIDTH:-1024}" --height "''${PLSRDP_HEIGHT:-768}"
    fi
    exec ${kwin}/bin/kwin_wayland_wrapper --xwayland
  '';

  # What the future helper's session child will exec.
  sessionStart = pkgs.writeShellScript "spike-session-start" ''
    export PLSRDP_SESSION=1 PLSRDP_WIDTH=1280 PLSRDP_HEIGHT=800
    export XDG_SESSION_TYPE=wayland XDG_CURRENT_DESKTOP=KDE XDG_SESSION_DESKTOP=KDE
    exec ${pkgs.kdePackages.plasma-workspace}/libexec/plasma-dbus-run-session-if-needed \
      ${pkgs.kdePackages.plasma-workspace}/bin/startplasma-wayland >/tmp/startplasma.log 2>&1
  '';
in
{
  name = "spike-s1-s4";
  globalTimeout = 420;

  nodes.server = {
    services.desktopManager.plasma6.enable = true;
    # Normally pulled in by a display manager; without it Mesa's EGL vendor is missing and KWin aborts.
    hardware.graphics.enable = true;
    services.getty.autologinUser = "alice";
    users.users.alice = {
      isNormalUser = true;
      password = "alicepw";
    };
    environment.loginShellInit = ''
      if [ "$(tty)" = /dev/tty1 ] && [ "$USER" = alice ]; then exec ${sessionStart}; fi
    '';
    # Must be a drop-in: replacing the unit loses upstream's BusName=, which implies Type=dbus and is
    # what makes the rest of Plasma wait until KWin has exported WAYLAND_DISPLAY.
    systemd.user.services.plasma-kwin_wayland = {
      overrideStrategy = "asDropin";
      serviceConfig.ExecStart = [
        ""
        "${kwinLauncher}"
      ];
    };
    environment.systemPackages = with pkgs; [
      wayland-utils
      kdePackages.libkscreen
      kdePackages.spectacle
      jq
    ];
    virtualisation = {
      memorySize = 4096;
      cores = 4;
    };
  };

  testScript = ''
    import json, os
    out_dir = os.environ.get("out", ".")

    def alice(cmd, check=True):
        # The user manager's environment already carries WAYLAND_DISPLAY etc. (synced by startplasma).
        run = f"systemd-run --user -M alice@ --wait --pipe --quiet -E PATH=/run/wrappers/bin:/run/current-system/sw/bin -- /run/current-system/sw/bin/timeout 30 {cmd if cmd.startswith('/') else '/run/current-system/sw/bin/' + cmd}"
        return (server.succeed if check else server.execute)(run)

    def save(name, text):
        with open(f"{out_dir}/{name}", "w") as f:
            f.write(text if isinstance(text, str) else repr(text))
        print(f"===== {name} =====\n{text}\n===== end {name} =====")

    try:
        server.wait_for_unit("multi-user.target")
        server.wait_until_succeeds("pgrep -u alice -f bin/plasmashell", timeout=90)
        # Let the shell finish loading before probing.
        server.sleep(15)

        # S1: KWin runs on the virtual backend with our size, and the Plasma shell is up.
        save("kwin-unit.txt", server.succeed("systemctl --user -M alice@ status plasma-kwin_wayland.service --no-pager -l || true"))
        save("kwin-cmdline.txt", server.succeed("ps -u alice -o pid,args | grep -E 'kwin_wayland|plasmashell|startplasma' || true"))
        save("user-units.txt", server.succeed("systemctl --user -M alice@ list-units --no-pager --all | grep -iE 'plasma|kwin|kde' || true"))
        save("startplasma.log", server.succeed("cat /tmp/startplasma.log || true"))

        failed = server.succeed("systemctl --user -M alice@ list-units --failed --no-legend --plain")
        save("failed-units.txt", failed)
        save("coredumps.txt", server.succeed("coredumpctl list --no-pager 2>&1 || true"))

        # S2: which restricted globals a plain (non-sandboxed) user-unit client sees.
        info = alice("wayland-info")
        save("wayland-info.txt", info)
        for g in ["zkde_screencast_unstable_v1", "org_kde_kwin_fake_input", "kde_output_management_v2", "ext_data_control_manager_v1"]:
            print(f"S2 global {g}: {'PRESENT' if g in info else 'missing'}")

        # S3: resize the virtual output at runtime via a custom mode.
        before = alice("kscreen-doctor -j")
        save("kscreen-before.json", before)
        outs = json.loads(before)["outputs"]
        oid = outs[0]["id"]
        alice(f"kscreen-doctor output.{oid}.addCustomMode.1600.900.60000.full", check=False)
        server.sleep(2)
        r = alice(f"kscreen-doctor output.{oid}.mode.1600x900@60", check=False)
        save("kscreen-setmode.txt", repr(r))
        server.sleep(3)
        after = alice("kscreen-doctor -j")
        save("kscreen-after.json", after)

        # Screenshot of the virtual output.
        alice("spectacle -b -n -f -o /tmp/shot.png", check=False)
        server.copy_from_machine("/tmp/shot.png")

        # S4: what logind reports for the sessions.
        save("loginctl-sessions.json", server.succeed("loginctl list-sessions --json=short"))
        sessions = json.loads(server.succeed("loginctl list-sessions --json=short"))
        details = ""
        for s in sessions:
            details += server.succeed(f"loginctl show-session {s['session']} -p Id -p Name -p Type -p Class -p Remote -p Seat -p State -p Active -p Service -p Desktop -p VTNr -p Leader") + "\n"
        details += server.succeed("loginctl show-user alice -p Display -p State -p Sessions")
        save("loginctl-details.txt", details)
    finally:
        save("user-journal.txt", server.succeed("journalctl -b _UID=1000 --no-pager -o short-precise | grep -vE 'dbus-broker|Notifications' | tail -n 300 || true"))
        save("startplasma-final.log", server.succeed("cat /tmp/startplasma.log || true"))
        save("journal.txt", server.succeed("journalctl -b --no-pager -o short-precise | tail -50"))
        save("ps.txt", server.succeed("ps -eo user,pid,args"))
        server.screenshot("console")
  '';
}
