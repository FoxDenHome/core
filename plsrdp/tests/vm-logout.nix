# M6: logging out from inside Plasma, through the RDP client's input, tears everything
# down: the logind session closes, the helper closes the PAM session, no process of the
# user is left, and the next login starts a fresh session.
{
  name = "vm-logout";

  nodes.server.imports = [ ./common.nix ];

  testScript = builtins.readFile ./lib.py + ''
    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)
        code, body = login(server, "alice", "alicepw", width=1280, height=800)
        assert code == 200 and body["status"] == "ok", (code, body)
        wait_for_plasma(server, "alice")
        wait_for_agent(server, "alice")
        (session,) = plsrdp_sessions(server, "alice")

        # KRunner's contacts search starts Akonadi, whose first run (setting up its MariaDB)
        # takes seconds. Logging out in the middle of that makes a re-activated
        # akonadi_control abort: a Plasma/Akonadi race, not ours. Let it finish first.
        # Plasma may have started it already (it does right after the splash screen), in
        # which case this fails; either way, wait until it is up.
        in_session(server, "alice", "akonadictl start", check=False)
        server.wait_until_succeeds(
            "journalctl -b _UID=1000 -o cat | grep -q 'Akonadi server is now operational'", timeout=120
        )
        server.sleep(5)

        with subtest("logging out through the client ends the logind session"):
            # KRunner's session runner offers "Log Out"; the confirmation screen takes Enter.
            status, stats, err = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/logout", seconds=40,
                actions="wait 3000; key alt+space; wait 3000; type logout; wait 3000; key enter; wait 5000; key enter",
                check=False,
            )
            # The agent says goodbye (Disconnect Provider Ultimatum) instead of just dropping.
            assert status == 0 and stats is not None, (status, err)
            assert "logging off" in stats["ended"], stats
            server.wait_until_succeeds(f"! loginctl show-session {session} -p State --value 2>/dev/null | grep -q .", timeout=90)
            assert plsrdp_sessions(server, "alice") == [], plsrdp_sessions(server, "alice")

        with subtest("the helper closed the PAM session"):
            server.wait_until_succeeds(f"journalctl -b -o cat | grep -q 'closed PAM session {session}$'", timeout=60)

        with subtest("no process of alice is left"):
            # user@.service stops UserStopDelaySec (10 s) after the last session.
            server.wait_until_succeeds("! pgrep -u alice", timeout=90)
            server.succeed("journalctl -b -u plsrdpd -o cat | grep -q 'agent unregistered.* uid=1000'")

        with subtest("the next login starts a fresh session"):
            code, body = login(server, "alice", "alicepw", width=1280, height=800)
            assert code == 200 and body["status"] == "ok", (code, body)
            wait_for_plasma(server, "alice")
            (fresh,) = plsrdp_sessions(server, "alice")
            assert fresh != session, (fresh, session)
            server.wait_until_succeeds(
                "test $(journalctl -b -u plsrdpd -o cat | grep -c 'agent registered.* uid=1000') -ge 2", timeout=90
            )
            _, stats, _ = rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/fresh", seconds=5)
            assert not stats["uniform"], stats

        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
