# M7: services.plsrdp.idleLogoutMinutes logs out a session nobody has been connected to
# for that long, and never one with a client connected.
{
  name = "vm-idle";

  nodes.server = {
    imports = [ ./common.nix ];
    services.plsrdp.idleLogoutMinutes = 1;
  };

  testScript = builtins.readFile ./lib.py + ''
    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)
        code, body = login(server, "alice", "alicepw", width=1280, height=800)
        assert code == 200 and body["status"] == "ok", (code, body)
        wait_for_plasma(server, "alice")
        wait_for_agent(server, "alice")
        (session,) = plsrdp_sessions(server, "alice")
        assert agent_log(server, "alice", "idle logout is on minutes=1"), "idle logout not configured"

        with subtest("a connected client keeps the session past the timeout"):
            _, stats, _ = rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/long", seconds=90)
            assert not stats["uniform"], stats
            assert stats["ended"] == "timeout", stats  # we hung up; the agent did not
            assert plsrdp_sessions(server, "alice") == [session], plsrdp_sessions(server, "alice")

        with subtest("the timeout counts from when the client left"):
            server.sleep(40)
            assert plsrdp_sessions(server, "alice") == [session], plsrdp_sessions(server, "alice")

        with subtest("then the session is logged out"):
            server.wait_until_succeeds(f"! loginctl show-session {session} -p State --value 2>/dev/null | grep -q .", timeout=120)
            assert plsrdp_sessions(server, "alice") == [], plsrdp_sessions(server, "alice")
            assert agent_log(server, "alice", "no client for too long; logging the session out")
            server.wait_until_succeeds(f"journalctl -b -o cat | grep -q 'closed PAM session {session}$'", timeout=60)

        with subtest("logging in again starts a fresh session"):
            code, body = login(server, "alice", "alicepw", width=1280, height=800)
            assert code == 200 and body["status"] == "ok", (code, body)
            wait_for_plasma(server, "alice")
            (fresh,) = plsrdp_sessions(server, "alice")
            assert fresh != session, (fresh, session)

        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
