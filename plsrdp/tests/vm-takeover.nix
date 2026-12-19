# conflictPolicy = "takeover" (docs/spikes/S7.md): alice is logged in at the machine
# (SDDM autologin, on tty1) and logs in remotely. Her desktop leaves the monitors for
# plsrdp-guard's screen and is streamed to the client; nothing at the machine gets back
# to it without her password (VT switching is locked, Ctrl+Alt+Del does nothing). Her
# password at the guard brings it back to the monitors and ends the remote connection;
# the next remote login takes it over again.
{
  name = "vm-takeover";

  nodes.server =
    { pkgs, ... }:
    {
      imports = [ ./common.nix ];
      services.plsrdp.conflictPolicy = "takeover";
      services.displayManager = {
        sddm.enable = true;
        sddm.wayland.enable = true;
        autoLogin = {
          enable = true;
          user = "alice";
        };
        defaultSession = "plasma";
      };
      # KWin needs a DRM device for the local Wayland session.
      virtualisation.qemu.options = [ "-vga none -device virtio-gpu-pci" ];
      virtualisation.memorySize = 6144;
      environment.systemPackages = [ pkgs.kbd ];
    };

  testScript = builtins.readFile ./lib.py + ''
    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)

        with subtest("alice is at the machine"):
            retry(lambda _: desktop_of(server, "alice") is not None, timeout_seconds=180)
            wait_for_plasma(server, "alice")
            desktop = desktop_of(server, "alice")
            assert desktop is not None
            sid = desktop  # a plain str, also inside the lambdas below
            alice_vt = fgconsole(server)
            assert session_prop(server, sid, "Active") == "yes"
            wait_for_agent(server, "alice")
            server.screenshot("1-local")

        with subtest("a remote login takes her desktop off the monitors"):
            code, body = login(server, "alice", "alicepw")
            assert code == 200 and body["status"] == "ok", (code, body)
            assert body["session_id"] == sid, body
            assert guard_log(server, "holding the seat on VT")
            guard_vt = fgconsole(server)
            assert guard_vt != alice_vt
            assert session_prop(server, sid, "Active") == "no"
            assert seat_marked_held(server)
            server.sleep(2)
            server.screenshot("2-guard")

        with subtest("the remote client gets the desktop"):
            _, stats, _ = rdp(server, body["token"], "alice", "/tmp/remote1", seconds=5)
            server.copy_from_machine("/tmp/remote1/last.png", "remote1")
            assert (stats["width"], stats["height"]) == (1280, 800), stats
            assert not stats["uniform"], stats

        with subtest("nothing at the machine gets to the desktop"):
            assert_seat_held(server, sid, guard_vt)
            server.send_key("ctrl-alt-delete")
            server.wait_until_succeeds(
                "journalctl -b -u plsrdp-ctrl-alt-del.service -o cat | grep -q 'Ctrl+Alt+Del ignored'", timeout=30
            )
            server.sleep(2)
            server.fail("systemctl list-jobs --no-legend | grep -E 'reboot|shutdown'")
            assert fgconsole(server) == guard_vt
            server.send_chars("wrongpw\n")
            server.wait_until_succeeds("journalctl -b -u plsrdp-guard -o cat | grep -q 'authentication of \"alice\" failed'", timeout=30)
            assert fgconsole(server) == guard_vt
            assert session_prop(server, sid, "Active") == "no"

        with subtest("her password at the guard brings the desktop back and ends the connection"):
            # A client connected while she comes back.
            token = token_for(server, "alice", "alicepw")
            server.succeed(
                "systemd-run --unit=viewer -- plsrdp-testclient gateway --host localhost:443"
                f" --token {token} --username alice --width 1280 --height 800 --seconds 60 --out /tmp/viewer"
            )
            server.wait_until_succeeds("journalctl -b _SYSTEMD_USER_UNIT=plsrdp-agent.service -o cat | grep -q 'RDP connection from plsrdpd'", timeout=60)
            server.sleep(5)
            server.send_chars("alicepw\n")
            retry(lambda _: session_prop(server, sid, "Active") == "yes", timeout_seconds=30)
            assert fgconsole(server) == alice_vt
            server.wait_until_succeeds("journalctl -b _SYSTEMD_USER_UNIT=plsrdp-agent.service -o cat | grep -q \"on the machine's monitors now\"", timeout=30)
            server.wait_until_fails("systemctl is-active viewer.service", timeout=30)
            server.wait_until_fails("systemctl is-active plsrdp-guard.service", timeout=30)
            assert session_prop(server, sid, "LockedHint") == "no"
            assert not seat_marked_held(server)
            server.sleep(5)
            server.screenshot("3-back-local")
            server.succeed("pgrep -u alice kwin_wayland")
            # VT switching works again.
            server.send_key("ctrl-alt-f3")
            server.sleep(2)
            assert fgconsole(server) == 3
            server.send_key(f"ctrl-alt-f{alice_vt}")
            server.sleep(2)
            assert fgconsole(server) == alice_vt

        with subtest("the next remote login takes it over again"):
            _, stats, _ = rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/remote2", seconds=5)
            server.copy_from_machine("/tmp/remote2/last.png", "remote2")
            assert not stats["uniform"], stats
            assert session_prop(server, sid, "Active") == "no"
            guard_vt = fgconsole(server)
            assert guard_vt != alice_vt

        with subtest("logging out remotely gives the seat back"):
            server.succeed(f"loginctl terminate-session {sid}")
            server.wait_until_fails("systemctl is-active plsrdp-guard.service", timeout=90)
            assert guard_log(server, "no desktop left on the seat")
            server.succeed("timeout 5 chvt 3")
            assert fgconsole(server) == 3

        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
