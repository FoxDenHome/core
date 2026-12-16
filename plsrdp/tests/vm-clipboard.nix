# M7: plain-text clipboard sync between the remote session and the client (CLIPRDR over
# ext-data-control), both ways, and the admin switch that turns it off.
{
  name = "vm-clipboard";

  nodes.server =
    { pkgs, ... }:
    {
      imports = [ ./common.nix ];
      environment.systemPackages = [ pkgs.wl-clipboard ];
    };

  testScript = builtins.readFile ./lib.py + ''
    FROM_SERVER = "copied in the session: grüße ✓"
    FROM_CLIENT = "copied on the client: ünïcödé ✓"

    def background_client(name, actions, seconds=30):
        token = token_for(server, "alice", "alicepw")
        server.succeed(
            f"(plsrdp-testclient gateway --host localhost:443 --token {token} --username alice"
            f" --width 1280 --height 800 --seconds {seconds} --out /tmp/{name}"
            f" --actions {shlex.quote(actions)} > /tmp/{name}.json 2>/tmp/{name}.err &)"
        )
        server.wait_until_succeeds(f"grep -q 'plsrdp_testclient.*connected' /tmp/{name}.err", timeout=30)

    copies = [0]

    def copy_in_session(text):
        # wl-copy must keep running to own the selection; in_session's unit would kill it.
        copies[0] += 1
        server.succeed(
            f"systemd-run --user -M alice@ --collect --unit wl-copy-{copies[0]} -E PATH={SW}"
            f" -- {SW}/wl-copy --foreground {shlex.quote(text)}"
        )
        server.wait_until_succeeds(f"test \"$(systemd-run --user -M alice@ --wait --pipe --quiet -E PATH={SW} -- {SW}/wl-paste -n)\" = {shlex.quote(text)}", timeout=30)

    def stats_of(name):
        server.wait_until_succeeds(f"test -s /tmp/{name}.json", timeout=90)
        return json.loads(server.succeed(f"tail -1 /tmp/{name}.json"))

    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)
        code, body = login(server, "alice", "alicepw")
        assert code == 200, (code, body)
        wait_for_plasma(server, "alice")
        wait_for_agent(server, "alice")
        server.wait_until_succeeds(
            "journalctl -b _UID=1000 _SYSTEMD_USER_UNIT=plsrdp-agent.service -o cat | grep -q 'clipboard ready'", timeout=30
        )

        with subtest("text copied in the session reaches the client"):
            copy_in_session(FROM_SERVER)
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/clip-get", seconds=8,
                actions="wait 3000; clip-get; wait 3000",
            )
            assert stats["clipboard_channel"], stats
            assert stats["clipboard_received"] == FROM_SERVER, stats

        with subtest("a copy in the session while connected is announced to the client"):
            background_client("clip-announce", "wait 6000; clip-get", seconds=10)
            copy_in_session("announced-text")
            stats = stats_of("clip-announce")
            assert 13 in stats["clipboard_server_formats"], stats  # CF_UNICODETEXT
            assert stats["clipboard_received"] == "announced-text", stats

        with subtest("text copied on the client can be pasted in the session"):
            background_client("clip-set", f"wait 2000; clip-set {FROM_CLIENT}", seconds=10)
            server.wait_until_succeeds(
                f"test \"$(systemd-run --user -M alice@ --wait --pipe --quiet -E PATH={SW} -- {SW}/wl-paste -n)\" = {shlex.quote(FROM_CLIENT)}",
                timeout=30,
            )
            stats = stats_of("clip-set")
            assert stats["clipboard_requests_served"] >= 1, stats

        with subtest("the pasted text stays available after the client is gone"):
            out = in_session(server, "alice", "wl-paste -n")
            assert out == FROM_CLIENT, out

        with subtest("a later client is offered what an earlier client copied"):
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/clip-later", seconds=5,
                actions="wait 3000; clip-get",
            )
            assert stats["clipboard_server_formats"] == [13], stats
            assert stats["clipboard_received"] == FROM_CLIENT, stats

        with subtest("the client's own copy is not echoed back to it"):
            background_client("clip-echo", "wait 2000; clip-set echo-check", seconds=8)
            stats = stats_of("clip-echo")
            # It announced text and was asked for it, but got no copy announcement back.
            assert stats["clipboard_requests_served"] >= 1, stats
            assert stats["clipboard_announcements"] == 1, stats  # only the one on connecting


        with subtest("clipboard.enable = false: no clipboard channel"):
            # What services.plsrdp.clipboard.enable = false sets, as a runtime drop-in.
            server.succeed(
                "mkdir -p /run/systemd/user/plsrdp-agent.service.d"
                " && printf '[Service]\\nEnvironment=PLSRDP_CLIPBOARD=false\\n' > /run/systemd/user/plsrdp-agent.service.d/off.conf"
                " && systemctl --user -M alice@ daemon-reload"
            )
            t = server.succeed("date +%s").strip()
            server.succeed("systemctl --user -M alice@ restart plsrdp-agent.service")
            server.wait_until_succeeds(
                f"journalctl -b -u plsrdpd --since '@{t}' -o cat | grep -q 'agent registered.* uid=1000'", timeout=60
            )
            copy_in_session("secret")
            status, stats, err = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/clip-off", seconds=5,
                actions="wait 3000; clip-get", check=False,
            )
            # Either the action fails for lack of a channel, or nothing comes back.
            assert stats is None or not stats["clipboard_channel"], stats
            assert agent_log(server, "alice", "clipboard sync is disabled"), "agent did not disable the clipboard"
            assert "secret" not in (err or ""), err

        assert_no_failed_user_units(server, "alice")
        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
