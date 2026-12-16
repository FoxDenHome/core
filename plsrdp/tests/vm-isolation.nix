# M4: two users at once. Each one-time token reaches only its own user's agent; reused,
# forged or cross-user credentials are rejected; agents can only register as themselves.
{
  name = "vm-isolation";

  nodes.server = {
    imports = [ ./common.nix ];
    # Two Plasma sessions on llvmpipe.
    virtualisation.memorySize = 6144;
  };

  testScript = builtins.readFile ./lib.py + ''
    CONNECTED = "RDP connection from plsrdpd"
    REJECTED = "rejecting RDP credentials"

    def refused(err, status):
        assert f"HTTP Some({status})" in err, err

    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)
        for user, pw in [("alice", "alicepw"), ("bob", "bobpw")]:
            code, body = login(server, user, pw, width=1280, height=800)
            assert code == 200, (user, code, body)
        for user in ["alice", "bob"]:
            wait_for_plasma(server, user)
            wait_for_agent(server, user)

        with subtest("each token reaches its own user's agent"):
            rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/iso-alice")
            assert len(agent_log(server, "alice", CONNECTED)) == 1
            assert len(agent_log(server, "bob", CONNECTED)) == 0
            rdp(server, token_for(server, "bob", "bobpw"), "bob", "/tmp/iso-bob")
            assert len(agent_log(server, "bob", CONNECTED)) == 1
            assert len(agent_log(server, "alice", CONNECTED)) == 1
            server.copy_from_machine("/tmp/iso-alice/last.png", "alice")
            server.copy_from_machine("/tmp/iso-bob/last.png", "bob")

        with subtest("a token works once"):
            t = token_for(server, "alice", "alicepw")
            rdp(server, t, "alice", "/tmp/iso-once")
            status, _, err = rdp(server, t, "alice", "/tmp/iso-twice", check=False)
            assert status != 0
            refused(err, 401)

        with subtest("forged tokens are refused by the gateway"):
            for forged in ["0" * 64, "not-a-token"]:
                status, _, err = rdp(server, forged, "alice", "/tmp/iso-forged", check=False)
                assert status != 0
                refused(err, 401)

        with subtest("bob's token cannot log in as alice"):
            before = len(agent_log(server, "alice", CONNECTED))
            status, _, _ = rdp(server, token_for(server, "bob", "bobpw"), "alice", "/tmp/iso-cross", check=False)
            assert status != 0
            # It went to bob's agent (the token decides), which refused the username.
            server.wait_until_succeeds(f"journalctl -b _UID=1001 -o cat | grep -q '{REJECTED}.*username=alice'")
            assert len(agent_log(server, "alice", CONNECTED)) == before

        with subtest("the RDP password must be the token"):
            status, _, _ = rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/iso-pw", password="alicepw", check=False)
            assert status != 0
            assert len(agent_log(server, "alice", REJECTED)) == 1

        with subtest("an agent registers only as the uid it runs as"):
            def registered_pid(uid):
                return server.succeed(
                    f"journalctl -b -u plsrdpd.service -o cat | grep -E 'agent registered uid={uid} ' | tail -n1 | grep -oE 'pid=[0-9]+'"
                ).strip()

            bob_agent = "pid=" + server.succeed("systemctl --user -M bob@ show -p MainPID --value plsrdp-agent.service").strip()
            assert registered_pid(1001) == bob_agent
            # bob registers a fake agent (Hello{version: 1} in postcard is 00 01). The kernel
            # reports bob's uid, so it can only ever stand in for bob.
            server.succeed(
                "systemd-run --unit fake-agent --uid bob"
                f" -- {SW}/sh -c '(printf \"\\000\\001\"; {SW}/sleep 60) | {SW}/socat - UNIX-CONNECT:/run/plsrdp/agent.sock,type=5'"
            )
            # It registers as uid 1001 (bob), with a pid other than bob's agent.
            server.wait_until_succeeds(
                f"journalctl -b -u plsrdpd.service -o cat | grep -E 'agent registered uid=1001 ' | grep -vE '{bob_agent}( |$)'",
                timeout=10,
            )
            # alice's connections still go to alice's agent.
            before = len(agent_log(server, "alice", CONNECTED))
            rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/iso-after-fake")
            assert len(agent_log(server, "alice", CONNECTED)) == before + 1
            # bob's real agent notices it was replaced, registers again (newest wins) and
            # serves bob as before.
            server.wait_until_succeeds(f"test \"$(journalctl -b -u plsrdpd.service -o cat | grep -E 'agent registered uid=1001 ' | tail -n1 | grep -oE 'pid=[0-9]+')\" = {bob_agent}", timeout=30)
            server.execute("systemctl stop fake-agent")
            rdp(server, token_for(server, "bob", "bobpw"), "bob", "/tmp/iso-bob-again")

        with subtest("secrets never reach the logs"):
            server.fail("journalctl -b | grep -E 'alicepw|bobpw'")

        for user in ["alice", "bob"]:
            assert_no_failed_user_units(server, user)
        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
