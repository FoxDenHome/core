# Logging in at the machine wins over plsrdp: when alice logs in at SDDM while she has a
# remote session, plsrdp-pam-hook ends the remote session before SDDM starts her local
# Plasma (both would share one systemd user manager, docs/spikes/S4.md). A wrong password
# at the greeter changes nothing, and other users' remote sessions are unaffected.
{
  name = "vm-local-login";

  nodes.server =
    { lib, ... }:
    {
      imports = [ ./common.nix ];
      services.displayManager = {
        sddm.enable = true;
        sddm.wayland.enable = true;
        defaultSession = "plasma";
      };
      # KWin needs a DRM device for the local Wayland session.
      virtualisation.qemu.options = [ "-vga none -device virtio-gpu-pci" ];
      virtualisation.memorySize = 6144;
    };

  testScript = builtins.readFile ./lib.py + ''
    def greeters():
        return [x["session"] for x in sessions(server) if x["class"] == "greeter"]

    def graphical(user):
        """(service, active) of the user's live graphical sessions."""
        props = [session_props(server, x["session"]) for x in user_sessions(server, user)]
        return [
            (p["Service"], p["Active"])
            for p in props
            if p["Type"] == "wayland" and p["State"] != "closing"
        ]

    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)

        with subtest("alice and bob are logged in remotely; the machine shows the greeter"):
            retry(lambda _: greeters() != [], timeout_seconds=120)
            for user in ("alice", "bob"):
                code, body = login(server, user, f"{user}pw")
                assert code == 200 and body["status"] == "ok", (user, code, body)
                wait_for_plasma(server, user)
            assert len(plsrdp_sessions(server, "alice")) == 1
            alice_remote = plsrdp_sessions(server, "alice")

        with subtest("a wrong password at the greeter leaves the remote session alone"):
            server.sleep(5)  # the greeter's password field
            server.send_chars("wrong\n")
            server.sleep(10)
            assert plsrdp_sessions(server, "alice") == alice_remote
            server.fail("journalctl -b -t plsrdp-pam-hook -o cat | grep -q 'logs in locally'")

        with subtest("logging in at the greeter ends alice's remote session"):
            server.send_chars("alicepw\n")
            server.wait_until_succeeds(
                "journalctl -b -t plsrdp-pam-hook -o cat | grep -q 'alice logs in locally; ending remote session'",
                timeout=60,
            )
            server.wait_until_succeeds(
                "journalctl -b -t plsrdp-pam-hook -o cat | grep -q 'the remote session of alice has ended'",
                timeout=60,
            )

            def back_local(_):
                g = graphical("alice")
                server.log(f"alice's graphical sessions: {g}")
                return g == [("sddm", "yes")]

            retry(back_local, timeout_seconds=120)
            wait_for_plasma(server, "alice")
            assert plsrdp_sessions(server, "alice") == []

        with subtest("bob's remote session is untouched"):
            assert len(plsrdp_sessions(server, "bob")) == 1, graphical("bob")
            wait_for_agent(server, "bob")
            _, stats, _ = rdp(server, token_for(server, "bob", "bobpw"), "bob", "/tmp/bob", seconds=5)
            assert not stats["uniform"], stats

        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
