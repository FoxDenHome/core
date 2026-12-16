# M6: disconnecting leaves the session running; logging in again reattaches the client to
# the same logind session, with its windows still open. Also survives plsrdpd and agent
# restarts, which only cost the agent a re-registration.
{
  name = "vm-reconnect";

  nodes.server =
    { pkgs, ... }:
    {
      imports = [ ./common.nix ];
      environment.systemPackages = [ pkgs.tesseract ];
    };

  testScript = builtins.readFile ./lib.py + ''
    TEXT = "PLSRDP RECONNECT MARKER"

    def connect_and_read(tag):
        """Connect, save the last frame, return the text tesseract reads in it."""
        _, stats, _ = rdp(server, token_for(server, "alice", "alicepw"), "alice", f"/tmp/{tag}", seconds=5)
        assert not stats["uniform"], stats
        server.copy_from_machine(f"/tmp/{tag}/last.png", tag)
        return server.succeed(f"tesseract /tmp/{tag}/last.png - 2>/dev/null")

    def wait_for_registration(after):
        server.wait_until_succeeds(
            f"journalctl -b -u plsrdpd --since '@{after}' -o cat | grep -q 'agent registered.* uid=1000'", timeout=60
        )

    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)
        code, body = login(server, "alice", "alicepw", width=1280, height=800)
        assert code == 200 and body["status"] == "ok", (code, body)
        wait_for_plasma(server, "alice")
        wait_for_agent(server, "alice")
        (session,) = plsrdp_sessions(server, "alice")

        with subtest("a window opened in the session shows up in the stream"):
            server.succeed(
                f"systemd-run --user -M alice@ --unit marker -E PATH=/run/wrappers/bin:{SW}"
                f" -- {SW}/konsole -p 'Font=Monospace,28' -e {SW}/sh -c 'echo {TEXT}; exec sleep infinity'"
            )
            server.wait_until_succeeds("pgrep -u alice -x sleep", timeout=60)
            pid = server.succeed("pgrep -u alice -x sleep").strip()
            server.sleep(5)
            text = connect_and_read("first")
            assert "RECONNECT" in text, text

        with subtest("the session stays up without a client"):
            server.sleep(20)
            assert plsrdp_sessions(server, "alice") == [session], plsrdp_sessions(server, "alice")

        with subtest("logging in again reattaches to the same session and window"):
            code, body = login(server, "alice", "alicepw", width=1280, height=800)
            assert code == 200 and body["status"] == "ok", (code, body)
            assert plsrdp_sessions(server, "alice") == [session], plsrdp_sessions(server, "alice")
            text = connect_and_read("second")
            assert "RECONNECT" in text, text
            assert server.succeed("pgrep -u alice -x sleep").strip() == pid
            # The helper started one session; every later login (each token is one) reattached.
            helper = server.succeed("journalctl -b -o cat | grep -E 'started session|reattaching'")
            assert helper.count("started session") == 1, helper
            assert f"reattaching to session {session}" in helper, helper

        with subtest("a second client replaces the first, which is told it was disconnected"):
            first = token_for(server, "alice", "alicepw")
            server.succeed(
                f"(plsrdp-testclient gateway --host localhost:443 --token {first} --username alice"
                " --width 1280 --height 800 --seconds 60 --out /tmp/replaced > /tmp/replaced.json 2>/tmp/replaced.err &)"
            )
            server.wait_until_succeeds("grep -q 'plsrdp_testclient.*connected' /tmp/replaced.err", timeout=30)
            connect_and_read("replacing")
            server.wait_until_succeeds("test -s /tmp/replaced.json", timeout=30)
            stats = json.loads(server.succeed("tail -1 /tmp/replaced.json"))
            assert "Another user connected" in stats["ended"], stats
            assert stats["seconds"] < 50, stats

        with subtest("restarting plsrdpd: the agent registers again and reconnecting works"):
            t = server.succeed("date +%s").strip()
            server.succeed("systemctl restart plsrdpd.service")
            server.wait_for_open_port(443)
            wait_for_registration(t)
            text = connect_and_read("after-daemon-restart")
            assert "RECONNECT" in text, text

        with subtest("restarting the agent: the session and window survive"):
            # A connected client is told the service was restarted (not that alice logged out).
            server.succeed(
                f"(plsrdp-testclient gateway --host localhost:443 --token {token_for(server, 'alice', 'alicepw')}"
                " --username alice --width 1280 --height 800 --seconds 60 --out /tmp/restarted"
                " > /tmp/restarted.json 2>/tmp/restarted.err &)"
            )
            server.wait_until_succeeds("grep -q 'plsrdp_testclient.*connected' /tmp/restarted.err", timeout=30)
            t = server.succeed("date +%s").strip()
            server.succeed("systemctl --user -M alice@ restart plsrdp-agent.service")
            server.wait_until_succeeds("test -s /tmp/restarted.json", timeout=30)
            stats = json.loads(server.succeed("tail -1 /tmp/restarted.json"))
            assert "administrative tool" in stats["ended"], stats
            wait_for_registration(t)
            text = connect_and_read("after-agent-restart")
            assert "RECONNECT" in text, text
            assert plsrdp_sessions(server, "alice") == [session], plsrdp_sessions(server, "alice")
            assert server.succeed("pgrep -u alice -x sleep").strip() == pid

        assert_no_failed_user_units(server, "alice")
        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
