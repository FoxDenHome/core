# M6: the session follows the client's size. A display-control request (the browser
# window was resized) resizes KWin's virtual output through a custom mode, the agent
# reactivates the client at the new size, and a client connecting at another size gets
# the session resized to it before the first frame. The client's desktop scale factor (a
# HiDPI browser) becomes the output's scale, at connect and on resize.
{
  name = "vm-resize";

  nodes.server.imports = [ ./common.nix ];

  testScript = builtins.readFile ./lib.py + ''
    def output_size():
        # KWin's view of the output, independent of what the agent reports.
        out = in_session(server, "alice", "kscreen-doctor -j")
        mode = json.loads(out)["outputs"][0]
        cur = next(m for m in mode["modes"] if m["id"] == mode["currentModeId"])
        return (cur["size"]["width"], cur["size"]["height"])

    def output_scale():
        out = in_session(server, "alice", "kscreen-doctor -j")
        return json.loads(out)["outputs"][0]["scale"]

    cursor_reads = []

    def cursor_pos():
        # KWin's pointer position in logical coordinates, printed by a KWin script.
        cursor_reads.append(None)
        name = f"plsrdp-cursor-{len(cursor_reads)}"
        js = 'print("%s " + workspace.cursorPos.x + " " + workspace.cursorPos.y);' % name
        server.succeed(f"echo {shlex.quote(js)} > /tmp/{name}.js && chmod 644 /tmp/{name}.js")
        out = in_session(
            server, "alice",
            f"busctl --user call org.kde.KWin /Scripting org.kde.kwin.Scripting loadScript ss /tmp/{name}.js {name}",
        )
        sid = out.split()[-1]
        in_session(server, "alice", f"busctl --user call org.kde.KWin /Scripting/Script{sid} org.kde.kwin.Script run")
        uid = server.succeed("id -u alice").strip()
        line = server.wait_until_succeeds(
            f"journalctl -b _UID={uid} -o cat | grep -E '{name} [0-9.-]+ [0-9.-]+$' | tail -1 | grep .", timeout=30
        )
        in_session(server, "alice", f"busctl --user call org.kde.KWin /Scripting org.kde.kwin.Scripting unloadScript s {name}")
        x, y = line.split()[-2:]
        return (float(x), float(y))

    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)
        code, body = login(server, "alice", "alicepw", width=1280, height=800)
        assert code == 200 and body["status"] == "ok", (code, body)
        wait_for_plasma(server, "alice")
        wait_for_agent(server, "alice")

        with subtest("a display-control request resizes the session"):
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/resize-live",
                seconds=15, actions="wait 3000; resize 1600 900",
            )
            server.copy_from_machine("/tmp/resize-live/last.png", "live")
            assert stats["reactivations"] >= 1, stats
            assert (stats["width"], stats["height"]) == (1600, 900), stats
            assert not stats["uniform"], stats
            assert output_size() == (1600, 900), output_size()

        with subtest("a client connecting at another size gets the session at its size"):
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/resize-connect",
                seconds=5, width=1024, height=768,
            )
            server.copy_from_machine("/tmp/resize-connect/last.png", "connect")
            assert (stats["width"], stats["height"]) == (1024, 768), stats
            assert stats["reactivations"] == 0, stats
            assert not stats["uniform"], stats
            assert output_size() == (1024, 768), output_size()

        with subtest("widths are rounded down to whole CVT cells"):
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/resize-odd",
                seconds=5, width=1023, height=701,
            )
            # The client keeps its 1023 wide window; the desktop fills all but a strip.
            assert (stats["width"], stats["height"]) == (1023, 701), stats
            assert not stats["uniform"], stats
            assert output_size() == (1016, 701), output_size()

        with subtest("out-of-range sizes leave the session as it is"):
            # ironrdp's acceptor only honours 200..=8192 at connect.
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/resize-tiny",
                seconds=5, width=1024, height=100,
            )
            assert output_size() == (1016, 701), output_size()

        with subtest("a HiDPI client gets the session scaled"):
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/resize-hidpi",
                seconds=5, width=2560, height=1600, scale=200,
            )
            assert (stats["width"], stats["height"]) == (2560, 1600), stats
            assert output_size() == (2560, 1600), output_size()
            assert abs(output_scale() - 2.0) < 0.01, output_scale()

        with subtest("pointer positions are scaled to the desktop's logical size"):
            rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/resize-pointer",
                seconds=6, width=2560, height=1600, scale=200,
                actions="wait 2500; move 2000 1000; wait 1500",
            )
            x, y = cursor_pos()
            assert abs(x - 1000) <= 1 and abs(y - 500) <= 1, (x, y)

        with subtest("display control carries the scale; a layout without one keeps it"):
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/resize-rescale",
                seconds=15, width=2560, height=1600, scale=200,
                actions="wait 3000; resize 1920 1200 150; wait 4000; resize 1600 1000",
            )
            assert (stats["width"], stats["height"]) == (1600, 1000), stats
            assert abs(output_scale() - 1.5) < 0.01, output_scale()

        with subtest("a client without a scale gets 100%"):
            rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/resize-plain",
                seconds=5, width=1280, height=800,
            )
            assert abs(output_scale() - 1.0) < 0.01, output_scale()

        assert agent_log(server, "alice", "output resized"), "agent never logged a resize"
        assert_no_failed_user_units(server, "alice")
        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
