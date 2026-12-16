# M3/M4: the session agent captures the KWin virtual output via PipeWire and serves it
# over RDP; the test client, going through plsrdpd's RDCleanPath gateway with a one-time
# token, receives real, changing desktop frames.
{
  name = "vm-stream";

  nodes.server.imports = [ ./common.nix ];

  testScript = builtins.readFile ./lib.py + ''
    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)
        code, body = login(server, "alice", "alicepw", width=1280, height=800)
        assert code == 200 and body["status"] == "ok", (code, body)
        wait_for_plasma(server, "alice")

        with subtest("the agent starts in the remote session and registers"):
            wait_for_agent(server, "alice")
            # Agents trust the registry because only its directory's owner can create it.
            server.succeed("test \"$(stat -c %U:%a /run/plsrdp)\" = plsrdp:755")
            server.succeed("test \"$(stat -c %U:%a /run/plsrdp/agent.sock)\" = plsrdp:666")
            # The unit's sandboxing took effect: no privilege gain, a seccomp filter.
            pid = server.succeed("systemctl --user -M alice@ show -p MainPID --value plsrdp-agent.service").strip()
            status = server.succeed(f"cat /proc/{pid}/status")
            assert "NoNewPrivs:\t1" in status and "Seccomp:\t2" in status, status

        with subtest("the client receives the desktop"):
            _, stats, _ = rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/stream-static", seconds=5)
            server.copy_from_machine("/tmp/stream-static/last.png", "static")
            assert (stats["width"], stats["height"]) == (1280, 800), stats
            assert not stats["uniform"], stats

        with subtest("the stream keeps up with changing content"):
            # Something that repaints continuously, so KWin produces frames.
            server.succeed(
                f"systemd-run --user -M alice@ --unit animate -E PATH=/run/wrappers/bin:{SW}"
                f" -- {SW}/konsole -e {SW}/sh -c 'while :; do date +%s.%N; sleep 0.05; done'"
            )
            server.wait_until_succeeds("pgrep -u alice -f bin/konsole", timeout=60)
            server.sleep(3)
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/stream-moving", seconds=10, min_updates=20
            )
            server.copy_from_machine("/tmp/stream-moving/last.png", "moving")
            save("stream-stats.json", json.dumps(stats, indent=2))

        assert_no_failed_user_units(server, "alice")
        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
