# conflictPolicy = "takeover" with seatSessions (docs/spikes/S7.md), under Plasma Login
# Manager: alice's remote login starts her desktop on the machine's seat, locked on the
# monitors until plsrdp-guard takes them, then streamed. Bob, logging in remotely
# meanwhile, gets a session without a seat. Alice's password at the guard brings her
# desktop to the monitors; her next remote login takes it back. One desktop, used from
# either side.
{
  name = "vm-seat-session";

  nodes.server =
    { pkgs, ... }:
    {
      imports = [ ./common.nix ];
      services.plsrdp.conflictPolicy = "takeover";
      services.displayManager = {
        plasma-login-manager.enable = true;
        defaultSession = "plasma";
      };
      virtualisation.qemu.options = [ "-vga none -device virtio-gpu-pci" ];
      virtualisation.memorySize = 6144;
      environment.systemPackages = [ pkgs.kbd ];
    };

  testScript = builtins.readFile ./lib.py + ''
    def greeter():
        return next((x["session"] for x in sessions(server) if x["class"] == "greeter"), None)

    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)
        retry(lambda _: greeter() is not None, timeout_seconds=120)
        greeter_vt = fgconsole(server)
        server.sleep(5)
        server.screenshot("1-greeter")

        with subtest("alice's remote login starts her desktop on the seat, held by the guard"):
            code, body = login(server, "alice", "alicepw")
            assert code == 200 and body["status"] == "ok", (code, body)
            sid = body["session_id"]
            p = session_props(server, sid)
            assert (p["Service"], p["Seat"], p["Remote"]) == ("plsrdp", "seat0", "no"), p
            alice_vt = int(session_prop(server, sid, "VTNr"))
            assert guard_log(server, "holding the seat on VT")
            guard_vt = fgconsole(server)
            assert guard_vt not in (alice_vt, greeter_vt)
            assert session_prop(server, sid, "Active") == "no"
            assert session_prop(server, sid, "LockedHint") == "no"
            server.sleep(2)
            server.screenshot("2-guard")

        with subtest("the client gets her desktop"):
            wait_for_plasma(server, "alice")
            wait_for_agent(server, "alice")
            _, stats, _ = rdp(server, body["token"], "alice", "/tmp/remote1", seconds=5)
            server.copy_from_machine("/tmp/remote1/last.png", "remote1")
            assert (stats["width"], stats["height"]) == (1280, 800), stats
            assert not stats["uniform"], stats
            # Input goes to her desktop: open KRunner and type into it.
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/input", seconds=8,
                actions="wait 1000;key alt+space;wait 1500;type plsrdpseat;wait 1500",
            )
            server.copy_from_machine("/tmp/input/last.png", "input")
            assert stats["input_steps_done"] == stats["input_steps"], stats

        with subtest("bob, logging in remotely meanwhile, gets a session without a seat"):
            code, b = login(server, "bob", "bobpw")
            assert code == 200 and b["status"] == "ok", (code, b)
            assert session_props(server, b["session_id"])["Seat"] == "", b
            wait_for_plasma(server, "bob")

        with subtest("nothing at the machine gets to her desktop"):
            assert_seat_held(server, sid, guard_vt)

        with subtest("her password at the guard brings her desktop to the monitors"):
            server.send_chars("alicepw\n")
            retry(lambda _: session_prop(server, sid, "Active") == "yes", timeout_seconds=30)
            assert fgconsole(server) == alice_vt
            server.wait_until_fails("systemctl is-active plsrdp-guard.service", timeout=30)
            server.sleep(5)
            server.screenshot("3-on-monitors")
            server.succeed("pgrep -u alice kwin_wayland")
            outputs = in_session(server, "alice", "kscreen-doctor -o 2>&1 || true")
            server.log(outputs)
            assert "Virtual-plsrdp" not in outputs, outputs

        with subtest("her next remote login takes it back"):
            _, stats, _ = rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/remote2", seconds=5)
            server.copy_from_machine("/tmp/remote2/last.png", "remote2")
            assert not stats["uniform"], stats
            assert session_prop(server, sid, "Active") == "no"
            assert fgconsole(server) not in (alice_vt, greeter_vt)

        with subtest("logging out gives the seat back to the login screen"):
            server.succeed(f"loginctl terminate-session {sid}")
            server.wait_until_fails("systemctl is-active plsrdp-guard.service", timeout=90)
            retry(lambda _: fgconsole(server) == greeter_vt, timeout_seconds=60)
            assert len(plsrdp_sessions(server, "bob")) == 1

        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
