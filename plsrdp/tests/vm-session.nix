# A login creates a real seatless, remote logind session running headless Plasma.
{
  name = "vm-session";

  nodes.server.imports = [ ./common.nix ];

  testScript = builtins.readFile ./lib.py + ''
    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)

        with subtest("login creates a logind session with the right properties"):
            code, body = login(server, "alice", "alicepw", width=1280, height=800)
            assert code == 200 and body["status"] == "ok", (code, body)
            sid = body["session_id"]
            props = session_props(server, sid)
            save("session-props.json", json.dumps(props, indent=2))
            expected = {"Type": "wayland", "Class": "user", "Remote": "yes", "Seat": "", "Service": "plsrdp"}
            for k, v in expected.items():
                assert props[k] == v, f"{k}: expected {v!r}, got {props[k]!r} ({props})"

        with subtest("headless Plasma runs at the requested size"):
            wait_for_plasma(server, "alice")
            server.succeed("pgrep -u alice -f 'kwin_wayland .*--virtual --width 1280 --height 800'")
            # Seatless sessions get no uaccess ACLs; without udmabuf KWin has no render device,
            # falls back to QPainter and crashes on screenshots / cannot screencast.
            server.fail("journalctl -b _UID=1000 | grep -q 'Found no render device'")
            # S1 regressions: nothing in the Plasma startup may fail or crash.
            assert_no_failed_user_units(server, "alice")
            assert_no_coredumps(server)
            session_screenshot(server, "alice", "alice-desktop")

        with subtest("the user's systemd units run (user@.service)"):
            server.wait_until_succeeds("systemctl --user -M alice@ is-active ssh-tpm-agent.service", timeout=60)

        with subtest("logging in again reuses the session"):
            code, body = login(server, "alice", "alicepw", width=1920, height=1080)
            assert code == 200 and body["session_id"] == sid, (code, body, sid)
            ours = [s for s in user_sessions(server, "alice") if session_props(server, s["session"])["Service"] == "plsrdp"]
            assert len(ours) == 1, ours
    finally:
        collect(server)
  '';
}
