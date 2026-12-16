# M5: a real browser on a second machine logs in through the web page and drives the
# remote Plasma session through the IronRDP web client.
{
  name = "vm-browser";
  enableOCR = true;

  nodes.server =
    { pkgs, ... }:
    {
      imports = [ ./common.nix ];
      environment.systemPackages = [ pkgs.wl-clipboard ];
    };

  nodes.client =
    { pkgs, ... }:
    {
      users.users.tester = {
        isNormalUser = true;
        password = "tester";
      };
      services.cage = {
        enable = true;
        user = "tester";
        # plsrdpd has a self-signed certificate in the test.
        program = toString [
          "${pkgs.chromium}/bin/chromium"
          "--kiosk"
          "--no-first-run"
          "--no-default-browser-check"
          "--ignore-certificate-errors"
          "--password-store=basic"
          "--user-data-dir=/tmp/chromium"
          "https://server/"
        ];
      };
      # Nothing may pop up over the page (save-password bubble, translate bar).
      programs.chromium = {
        enable = true;
        extraOpts = {
          PasswordManagerEnabled = false;
          TranslateEnabled = false;
          # Allow the async clipboard API without a prompt (1 = allow), like a user who
          # granted it once.
          DefaultClipboardSetting = 1;
        };
      };
      fonts.packages = [ pkgs.dejavu_fonts ];
      environment.systemPackages = [
        pkgs.wlr-randr
        pkgs.wl-clipboard
      ];
      # cage needs a virtio GPU; 1280x800 so the remote session is drawn 1:1.
      virtualisation.qemu.options = [ "-vga none -device virtio-gpu-pci,xres=1280,yres=800" ];
      virtualisation.memorySize = 2048;
    };

  testScript = builtins.readFile ./lib.py + ''
    MARKER = "/tmp/browser-marker"

    try:
        start_all()
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)

        with subtest("the browser shows the login page"):
            # cage started Chromium before the server was up; load the page afresh.
            client.wait_for_unit("cage-tty1.service")
            client.systemctl("restart cage-tty1.service")
            client.wait_for_text("Username", timeout=120)
            client.screenshot("login-page")

        with subtest("logging in connects to a new remote Plasma session"):
            client.send_chars("alice")
            client.send_key("tab")
            client.send_chars("alicepw\n")
            server.wait_until_succeeds("loginctl list-sessions --json=short | jq -e '.[] | select(.user == \"alice\" and .class == \"user\")'", timeout=60)
            wait_for_plasma(server, "alice")
            wait_for_agent(server, "alice")
            server.wait_until_succeeds("journalctl -b _UID=1000 _SYSTEMD_USER_UNIT=plsrdp-agent.service -o cat | grep -q 'RDP connection from plsrdpd'", timeout=90)
            # The session was sized from the browser window.
            server.succeed("pgrep -u alice -f 'kwin_wayland .*--virtual --width 1280 --height 800'")

        with subtest("the remote desktop is visible in the browser"):
            # A terminal with large text in the remote session; read it back by OCR.
            server.succeed(
                f"systemd-run --user -M alice@ --unit term -E PATH=/run/wrappers/bin:{SW}"
                f" -- {SW}/konsole -p 'Font=Monospace,24'"
            )
            server.wait_until_succeeds("pgrep -u alice -f bin/konsole", timeout=60)
            client.sleep(10)
            client.screenshot("remote-desktop")
            client.wait_for_text("alice@server", timeout=120)
            client.screenshot("remote-konsole")
            # Chromium decodes H.264 (WebCodecs), so the picture came as video.
            server.succeed(
                "journalctl -b _UID=1000 _SYSTEMD_USER_UNIT=plsrdp-agent.service -o cat"
                " | grep -q 'sending H.264 over the graphics pipeline'"
            )
            # The VM has no GPU: the default encoder choice (auto) fell back to OpenH264.
            assert agent_log(server, "alice", "H.264 encoder: OpenH264 \\(VA-API unavailable"), "no OpenH264 fallback"
            # The page asked for the session's sound (it plays it with Web Audio).
            assert agent_log(server, "alice", "streaming audio to the client"), "the browser did not take audio"

        with subtest("typing in the browser reaches the remote session"):
            client.send_chars(f"touch {MARKER}\n")
            server.wait_for_file(MARKER, timeout=60)
            server.succeed(f"test \"$(stat -c %U {MARKER})\" = alice")
            client.screenshot("after-typing")

        with subtest("the clipboard syncs between the browser and the remote session"):
            wl = "sudo -u tester XDG_RUNTIME_DIR=/run/user/$(id -u tester) WAYLAND_DISPLAY=wayland-0"
            # Remote -> browser: the web client writes the remote copy to the browser's clipboard.
            server.succeed(
                f"systemd-run --user -M alice@ --collect --unit wl-copy-remote -E PATH={SW}"
                f" -- {SW}/wl-copy --foreground from-the-remote-session"
            )
            client.wait_until_succeeds(f"test \"$({wl} wl-paste -n)\" = from-the-remote-session", timeout=60)
            # Browser -> remote: the web client picks up the local clipboard and sends it.
            client.succeed(f"{wl} wl-copy from-the-browser")  # forks to serve the selection
            server.wait_until_succeeds(
                f"test \"$(systemd-run --user -M alice@ --wait --pipe --quiet -E PATH={SW} -- {SW}/wl-paste -n)\" = from-the-browser",
                timeout=60,
            )

        with subtest("resizing the browser window resizes the remote session"):
            # Change the client's screen mode, as if the browser window was resized.
            randr = "sudo -u tester XDG_RUNTIME_DIR=/run/user/$(id -u tester) WAYLAND_DISPLAY=wayland-0 wlr-randr"
            output = client.succeed(f"{randr} | head -1").split()[0]
            client.succeed(f"{randr} --output {output} --custom-mode 1024x768")
            server.wait_until_succeeds(
                "journalctl -b _UID=1000 _SYSTEMD_USER_UNIT=plsrdp-agent.service -o cat"
                " | grep -q 'output resized w=1024 h=768'",
                timeout=60,
            )
            out = json.loads(in_session(server, "alice", "kscreen-doctor -j"))["outputs"][0]
            mode = next(m for m in out["modes"] if m["id"] == out["currentModeId"])
            assert (mode["size"]["width"], mode["size"]["height"]) == (1024, 768), mode
            # The H.264 surface follows the new size and still shows the session.
            server.wait_until_succeeds(
                "journalctl -b _UID=1000 _SYSTEMD_USER_UNIT=plsrdp-agent.service -o cat"
                " | grep -q 'new H.264 surface width=1024 height=768'",
                timeout=60,
            )
            client.sleep(5)
            client.screenshot("after-resize")
            client.wait_for_text("alice@server", timeout=120)
            # Still drawing and still taking input after the reactivation.
            client.send_chars(f"touch {MARKER}-resized\n")
            server.wait_for_file(f"{MARKER}-resized", timeout=60)

        with subtest("another client taking over is reported in the browser"):
            rdp(server, token_for(server, "alice", "alicepw"), "alice", "/tmp/takeover", seconds=3)
            client.wait_for_text("opened in another", timeout=60)
            client.screenshot("taken-over")

        assert_no_failed_user_units(server, "alice")
        assert_no_coredumps(server)
    finally:
        collect(server)
        try:
            client.screenshot("client-final")
        except Exception as e:
            client.log(f"screenshot failed: {e}")
  '';
}
