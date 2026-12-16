# Later: the session's sound reaches the client over RDPSND. The agent adds a "Remote
# audio" sink that applications play to by default and streams its monitor as 16-bit PCM;
# services.plsrdp.audio.enable = false turns it off.
{
  name = "vm-audio";

  nodes.server =
    { pkgs, ... }:
    {
      imports = [ ./common.nix ];
      environment.systemPackages = [ pkgs.sox ];
    };

  testScript = builtins.readFile ./lib.py + ''
    def default_sink():
        return in_session(
            server, "alice", "wpctl inspect @DEFAULT_AUDIO_SINK@ | sed -n 's/.*node.name = \"\\(.*\\)\"/\\1/p'"
        ).strip()

    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)
        code, body = login(server, "alice", "alicepw")
        assert code == 200, (code, body)
        assert body["audio"] is True, body  # the page turns on playback
        wait_for_plasma(server, "alice")
        wait_for_agent(server, "alice")
        server.wait_until_succeeds(
            "journalctl -b _UID=1000 _SYSTEMD_USER_UNIT=plsrdp-agent.service -o cat | grep -q 'audio ready'", timeout=60
        )

        with subtest("the session's default output is the remote audio sink"):
            server.wait_until_succeeds(
                f"test \"$(systemd-run --user -M alice@ --wait --pipe --quiet -E PATH={SW} -- {SW}/sh -c"
                " 'wpctl inspect @DEFAULT_AUDIO_SINK@' | grep -c plsrdp-sink)\" -ge 1",
                timeout=60,
            )
            assert default_sink() == "plsrdp-sink", default_sink()
            assert "Remote audio" in in_session(server, "alice", "wpctl status")

        with subtest("nothing plays: no audio is sent"):
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/audio-quiet", seconds=4, audio=True
            )
            assert stats["audio_peak"] == 0, stats
            # The client negotiated audio all the same.
            assert agent_log(server, "alice", "streaming audio to the client"), "no audio negotiation"

        with subtest("a tone played in the session reaches the client"):
            in_session(server, "alice", "sox -n /tmp/tone.wav synth 60 sine 440 vol 0.5")
            # pw-play exits 1 when stopped.
            server.succeed(
                f"systemd-run --user -M alice@ --collect --unit tone -p SuccessExitStatus=1 -E PATH={SW}"
                f" -- {SW}/pw-play /tmp/tone.wav"
            )
            server.wait_until_succeeds("pgrep -u alice -x pw-play", timeout=30)
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/audio-tone", seconds=6, audio=True
            )
            save("audio-stats.json", json.dumps(stats, indent=2))
            assert (stats["audio_rate"], stats["audio_channels"]) == (48000, 2), stats
            # About 6 s of 48 kHz stereo 16-bit is 1.1 MB; allow for the start and for
            # waves dropped when they queue up.
            assert stats["audio_bytes"] > 200_000, stats
            # vol 0.5 of full scale: a clear signal, not noise.
            assert stats["audio_peak"] > 8000, stats

        with subtest("a client without audio support still connects"):
            _, stats, _ = rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/audio-none", seconds=3)
            assert stats["audio_waves"] == 0, stats

        server.succeed("systemctl --user -M alice@ stop tone.service || true")

        with subtest("audio.enable = false: no sink, no audio"):
            # What services.plsrdp.audio.enable = false sets, as a runtime drop-in.
            server.succeed(
                "mkdir -p /run/systemd/user/plsrdp-agent.service.d"
                " && printf '[Service]\\nEnvironment=PLSRDP_AUDIO=false\\n' > /run/systemd/user/plsrdp-agent.service.d/off.conf"
                " && systemctl --user -M alice@ daemon-reload"
            )
            t = server.succeed("date +%s").strip()
            server.succeed("systemctl --user -M alice@ restart plsrdp-agent.service")
            server.wait_until_succeeds(
                f"journalctl -b -u plsrdpd --since '@{t}' -o cat | grep -q 'agent registered.* uid=1000'", timeout=60
            )
            assert agent_log(server, "alice", "audio is disabled"), "agent did not disable audio"
            server.wait_until_fails(
                f"systemd-run --user -M alice@ --wait --pipe --quiet -E PATH={SW} -- {SW}/wpctl status | grep -q 'Remote audio'",
                timeout=30,
            )
            # Without it a remote session has no output at all (it has no seat, so no sound card).
            out = in_session(server, "alice", "! pw-play /tmp/tone.wav 2>&1")
            assert "no target node" in out, out
            _, stats, _ = rdp(
                server, token_for(server, "alice", "alicepw"), "alice", "/tmp/audio-off", seconds=4, audio=True
            )
            assert stats["audio_waves"] == 0, stats

        assert_no_failed_user_units(server, "alice")
        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
