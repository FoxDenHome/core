# Later: native RDP clients on :3389. They log in with their password over TLS, plsrdpd
# redirects them (Server Redirection PDU, one-time routing token) and the reconnect goes to
# the session's agent. Checked at protocol level with plsrdp-testclient and end to end with
# FreeRDP on a second machine.
{
  name = "vm-native";
  enableOCR = true;

  nodes.server = {
    imports = [ ./common.nix ];
    services.plsrdp.rdp.enable = true;
  };

  nodes.client =
    { pkgs, ... }:
    {
      users.users.tester = {
        isNormalUser = true;
        password = "tester";
      };
      # FreeRDP runs once per arguments file the test writes, logging to /tmp/freerdp.log;
      # in between, cage shows an empty screen.
      services.cage = {
        enable = true;
        user = "tester";
        program = toString (
          pkgs.writeShellScript "freerdp-once" ''
            if [ -f /tmp/freerdp-args ]; then
              ${pkgs.freerdp}/bin/sdl-freerdp $(cat /tmp/freerdp-args) >> /tmp/freerdp.log 2>&1
              echo "freerdp exited $?" >> /tmp/freerdp.log
            fi
            exec sleep infinity
          ''
        );
      };
      fonts.packages = [ pkgs.dejavu_fonts ];
      # cage needs a virtio GPU; 1280x800 so the remote session is drawn 1:1.
      virtualisation.qemu.options = [ "-vga none -device virtio-gpu-pci,xres=1280,yres=800" ];
      virtualisation.memorySize = 2048;
    };

  testScript = builtins.readFile ./lib.py + ''
    def native(args, check=True, seconds=5):
        """plsrdp-testclient native; returns (status, parsed last JSON line or None, stderr)."""
        status, out = server.execute(
            f"timeout 180 plsrdp-testclient native --host localhost:3389 --width 1280 --height 800"
            f" --seconds {seconds} --out /tmp/native {args} 2>/tmp/native.err"
        )
        err = server.succeed("cat /tmp/native.err")
        server.log(f"native ({status}): {out}\n{err}")
        lines = out.strip().splitlines()
        result = json.loads(lines[-1]) if lines and lines[-1].startswith("{") else None
        if check:
            assert status == 0, f"testclient failed ({status}): {err}"
        return status, result, err

    def freerdp(args):
        # Stop the last run first, so its exit is not logged into the next one's log.
        client.succeed("systemctl kill -s KILL cage-tty1.service; systemctl stop cage-tty1.service")
        client.succeed("rm -f /tmp/freerdp.log")
        client.succeed(f"echo {shlex.quote(args)} > /tmp/freerdp-args")
        client.systemctl("start cage-tty1.service")

    try:
        start_all()
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(3389)

        with subtest("a wrong password is refused with a reason and starts nothing"):
            status, result, _ = native("--username alice --password wrong", check=False)
            assert status != 0 and result == {"refused": "ServerInsufficientPrivileges"}, (status, result)
            assert user_sessions(server, "alice") == [], sessions(server)
            server.succeed("journalctl -u plsrdpd -o cat | grep -q 'native RDP login refused.*AuthFailed'")

        with subtest("a native client logs in and is redirected to its new session"):
            _, stats, _ = native("--username alice --password alicepw", seconds=8)
            assert stats["redirected"], stats
            assert (stats["width"], stats["height"]) == (1280, 800), stats
            assert not stats["uniform"], stats
            [sid] = plsrdp_sessions(server, "alice")
            props = session_props(server, sid)
            assert (props["Type"], props["Remote"], props["Seat"]) == ("wayland", "yes", ""), props
            server.succeed("journalctl -u plsrdpd -o cat | grep -q 'native RDP connection handed to agent'")
            assert agent_log(server, "alice", "RDP connection from plsrdpd"), "the agent saw no connection"
            wait_for_plasma(server, "alice")

        with subtest("routing tokens are one-time tokens"):
            token = token_for(server, "alice", "alicepw")  # from the web login
            native(f"--username alice --routing-token {token}", seconds=3)
            status, _, _ = native(f"--username alice --routing-token {token}", check=False, seconds=3)
            assert status != 0, "a reused token was accepted"
            status, _, _ = native(f"--username alice --routing-token {'0' * 64}", check=False, seconds=3)
            assert status != 0, "a made-up token was accepted"
            server.succeed("journalctl -u plsrdpd -o cat | grep -q 'invalid, expired or reused routing token'")

        with subtest("a redirection's routing token alone does not log in"):
            # The routing token is sent before TLS, so anyone on the path can read it. The
            # password that goes with it only travels inside TLS, in the redirection.
            _, redirect, _ = native("--username alice --password alicepw --redirect-only")
            assert redirect["username"] == "alice", redirect
            assert len(redirect["password"]) == 64 and redirect["password"] != redirect["routing_token"], redirect
            rejected = int(server.succeed("journalctl -o cat | grep -c 'rejecting RDP credentials' || true"))
            status, _, _ = native(f"--username alice --routing-token {redirect['routing_token']}", check=False, seconds=3)
            assert status != 0, "the routing token was accepted as the password"
            server.wait_until_succeeds(
                f"test $(journalctl -o cat | grep -c 'rejecting RDP credentials') -gt {rejected}", timeout=30
            )
            # And with the right password, a fresh redirection connects.
            _, redirect, _ = native("--username alice --password alicepw --redirect-only")
            native(f"--username alice --routing-token {redirect['routing_token']} --password {redirect['password']}", seconds=3)

        with subtest("another user's routing token gives only that user's session"):
            bob = token_for(server, "bob", "bobpw")
            status, _, err = native(f"--username alice --routing-token {bob}", check=False, seconds=3)
            # The token is bob's: the connection goes to bob's agent, which refuses alice.
            assert status != 0, err
            wait_for_agent(server, "bob")

        with subtest("FreeRDP logs in, is redirected and shows the remote desktop"):
            server.succeed(
                f"systemd-run --user -M alice@ --unit term -E PATH=/run/wrappers/bin:{SW}"
                f" -- {SW}/konsole -p 'Font=Monospace,24'"
            )
            server.wait_until_succeeds("pgrep -u alice -f bin/konsole", timeout=60)
            client.wait_for_unit("cage-tty1.service")
            handed = int(server.succeed("journalctl -u plsrdpd -o cat | grep -c 'native RDP connection handed to agent'"))
            freerdp("/v:server /u:alice /p:alicepw /sec:tls /cert:ignore /size:1280x800 /log-level:INFO")
            # FreeRDP does not log redirections; plsrdpd does.
            server.wait_until_succeeds(
                "test $(journalctl -u plsrdpd -o cat | grep -c 'native RDP connection handed to agent')"
                f" -gt {handed}",
                timeout=60,
            )
            client.sleep(10)
            client.screenshot("freerdp-desktop")
            client.wait_for_text("alice@server", timeout=120)
            client.screenshot("freerdp-konsole")
            rdp_log = client.succeed("cat /tmp/freerdp.log")
            assert "rdpgfx_recv_pdu failed" not in rdp_log, rdp_log

        with subtest("typing in FreeRDP reaches the session"):
            client.send_chars("touch /tmp/native-marker\n")
            server.wait_for_file("/tmp/native-marker", timeout=60)
            server.succeed("test \"$(stat -c %U /tmp/native-marker)\" = alice")

        with subtest("FreeRDP with a wrong password is told why"):
            freerdp("/v:server /u:alice /p:nope /sec:tls /cert:ignore /log-level:INFO")
            client.wait_until_succeeds("grep -q 'freerdp exited' /tmp/freerdp.log", timeout=60)
            rdp_log = client.succeed("cat /tmp/freerdp.log")
            save("freerdp-refused.log", rdp_log)
            assert "INSUFFICIENT_PRIVILEGES" in rdp_log, rdp_log

        assert_no_failed_user_units(server, "alice")
        assert_no_coredumps(server)
    finally:
        collect(server)
        try:
            client.copy_from_machine("/tmp/freerdp.log")
        except Exception as e:
            client.log(f"no FreeRDP log: {e}")
  '';
}
