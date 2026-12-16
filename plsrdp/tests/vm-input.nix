# M4: keyboard and pointer input from the RDP client reach the remote Plasma session.
{
  name = "vm-input";

  nodes.server.imports = [ ./common.nix ];

  testScript = builtins.readFile ./lib.py + ''
    MARKER = "/tmp/plsrdp-marker"

    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)
        code, body = login(server, "alice", "alicepw", width=1280, height=800)
        assert code == 200, (code, body)
        wait_for_plasma(server, "alice")
        wait_for_agent(server, "alice")

        with subtest("keyboard: KRunner starts Konsole, typing runs a command in it"):
            # Wait for Konsole between the two connections instead of guessing how long it
            # takes to start: under load (all VM tests at once) a fixed delay was too short.
            # KRunner's first start can take longer than any fixed delay when the host is
            # busy, and keys typed before it shows go nowhere: retry until Konsole runs.
            for attempt in range(4):
                rdp(
                    server, token_for(server, "alice", "alicepw"), "alice", f"/tmp/input-krunner{attempt}", seconds=14,
                    actions="wait 2000; key esc; wait 1000; key alt+space; wait 4000; type konsole; wait 4000; key enter",
                )
                if server.execute("timeout 30 sh -c 'until pgrep -u alice -f bin/konsole; do sleep 1; done'")[0] == 0:
                    break
                server.copy_from_machine(f"/tmp/input-krunner{attempt}/last.png", f"krunner-attempt{attempt}")
            server.succeed("pgrep -u alice -f bin/konsole")
            server.sleep(5)  # its window maps and takes focus
            actions = (
                f"wait 2000; type touch {MARKER}; key enter; wait 2000;"
                # Maximize Konsole (KWin default Meta+PgUp) for the pointer test below.
                " key meta+pageup; wait 2000"
            )
            rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/input-keys", seconds=15, actions=actions)
            server.copy_from_machine("/tmp/input-keys/last.png", "keys")
            server.wait_for_file(MARKER, timeout=30)
            server.succeed(f"test \"$(stat -c %U {MARKER})\" = alice")

        with subtest("pointer: moving and clicking picks the window under the pointer"):
            # KWin's interactive window picker returns the window that receives the next click.
            server.succeed(
                "systemd-run --user -M alice@ --unit pick"
                f" -- {SW}/sh -c '{SW}/busctl --user --timeout=120 call org.kde.KWin /KWin org.kde.KWin queryWindowInfo > /tmp/picked.txt 2>&1'"
            )
            server.sleep(2)
            rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/input-pointer", seconds=10,
                actions="wait 2000; move 640 400; wait 500; click left; wait 2000",
            )
            server.wait_until_succeeds("grep -qi konsole /tmp/picked.txt", timeout=30)
            server.log(server.succeed("cat /tmp/picked.txt"))

        session_screenshot(server, "alice", "alice-after-input")
        assert_no_failed_user_units(server, "alice")
        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
