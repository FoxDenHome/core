# PAM authentication, allowedUsers, rate limiting and the helper's peer check.
{
  name = "vm-auth";

  nodes.server = {
    imports = [ ./common.nix ];
    services.plsrdp.allowedUsers = [ "alice" ];
  };

  testScript = builtins.readFile ./lib.py + ''
    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_unit("plsrdp-helper.socket")
        server.wait_for_open_port(443)

        with subtest("wrong password is 401 and creates no session"):
            code, body = login(server, "alice", "wrong-pw-1")
            assert code == 401 and body["error"] == "auth_failed", (code, body)
            assert user_sessions(server, "alice") == []

        with subtest("authenticated user outside allowedUsers looks like a wrong password"):
            # Telling the two apart would let clients test passwords of excluded accounts.
            code, body = login(server, "bob", "bobpw")
            assert code == 401 and body["error"] == "auth_failed", (code, body)
            assert user_sessions(server, "bob") == []
            server.succeed("journalctl -u plsrdp-helper -o cat | grep -q 'bob.*may not log in'")

        with subtest("unknown user looks like a wrong password"):
            code, _ = login(server, "mallory", "whatever")
            assert code == 401, code

        with subtest("cross-site login requests are refused before authentication"):
            for headers in ["-H 'Sec-Fetch-Site: cross-site'", "-H 'Origin: https://evil.example'"]:
                code = server.succeed(
                    f"curl -sk -o /tmp/xsite.json -w '%{{http_code}}' {headers} https://localhost/login"
                    " --data-urlencode username=alice --data-urlencode password=alicepw"
                ).strip()
                assert code == "403", (headers, code)
                assert json.loads(server.succeed("cat /tmp/xsite.json"))["error"] == "cross_site"
            assert user_sessions(server, "alice") == []

        with subtest("malformed requests are 400"):
            code, _ = login(server, "alice", "")
            assert code == 400, code
            code, _ = login(server, "-rf", "x")
            assert code == 400, code

        with subtest("10 failures lock out further attempts with 429"):
            # Three failures so far from this IP (alice, bob, mallory); seven more reach the limit of 10.
            for i in range(7):
                code, _ = login(server, "alice", f"wrong-pw-{i + 2}")
                assert code == 401, (i, code)
            code, body = login(server, "alice", "wrong-again")
            assert code == 429 and body["error"] == "rate_limited", (code, body)
            # Even the correct password is refused while locked out.
            code, _ = login(server, "alice", "alicepw")
            assert code == 429, code
            assert user_sessions(server, "alice") == []

        with subtest("helper only talks to the plsrdpd user"):
            # Group plsrdp only: other users cannot even connect.
            server.fail("su bob -s /bin/sh -c 'socat -u /dev/null UNIX-CONNECT:/run/plsrdp-helper.sock'")
            # root can connect (filesystem permits it) but SO_PEERCRED rejects it.
            server.succeed("socat -u /dev/null UNIX-CONNECT:/run/plsrdp-helper.sock || true")
            server.wait_until_succeeds("journalctl -u plsrdp-helper.service | grep -q 'rejecting connection from uid 0'")

        with subtest("secrets never reach the logs"):
            server.fail("journalctl -b | grep -E 'alicepw|bobpw|wrong-pw-'")
    finally:
        collect(server)
  '';
}
