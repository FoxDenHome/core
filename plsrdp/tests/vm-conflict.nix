# M6: a user logged in at the machine itself (here: SDDM autologin into Plasma) cannot
# also get a remote session: both would run Plasma in the same systemd user manager
# (docs/spikes/S4.md). The refusal comes only after authentication, and other users are
# unaffected.
{
  name = "vm-conflict";

  nodes.server =
    { lib, ... }:
    {
      imports = [ ./common.nix ];
      services.displayManager = {
        sddm.enable = true;
        sddm.wayland.enable = true;
        autoLogin = {
          enable = true;
          user = "alice";
        };
        defaultSession = "plasma";
      };
      # KWin needs a DRM device for the local Wayland session.
      virtualisation.qemu.options = [ "-vga none -device virtio-gpu-pci" ];
      virtualisation.memorySize = 6144;
    };

  testScript = builtins.readFile ./lib.py + ''
    def local_sessions(user):
        out = server.succeed("loginctl list-sessions --json=short")
        found = []
        for s in json.loads(out):
            if s["user"] != user:
                continue
            props = dict(
                l.split("=", 1)
                for l in server.succeed(f"loginctl show-session {s['session']} -p Type -p Class -p Service -p State").split()
            )
            if props["Class"] == "user" and props["Type"] in ("wayland", "x11") and props["Service"] != "plsrdp":
                found.append((s["session"], props))
        return found

    try:
        server.wait_for_unit("plsrdpd.service")
        server.wait_for_open_port(443)

        with subtest("alice is logged in locally"):
            server.wait_until_succeeds("pgrep -u alice -f bin/plasmashell", timeout=180)
            server.wait_until_succeeds("loginctl list-sessions --json=short | jq -e '.[] | select(.user == \"alice\")'")
            local = local_sessions("alice")
            assert len(local) == 1, local
            (local_id, props) = local[0]
            server.log(f"local session: {local_id} {props}")

        with subtest("a wrong password is 401: the conflict is not revealed before authentication"):
            code, body = login(server, "alice", "wrong")
            assert code == 401, (code, body)

        with subtest("alice's remote login is refused with the conflict error"):
            code, body = login(server, "alice", "alicepw")
            assert code == 409 and body["error"] == "local_session", (code, body)
            assert plsrdp_sessions(server, "alice") == [], plsrdp_sessions(server, "alice")
            server.succeed("journalctl -b -o cat | grep -q '\"alice\" has a local graphical session; refusing'")
            # Her local session is untouched.
            assert [s for s, _ in local_sessions("alice")] == [local_id]
            server.succeed("pgrep -u alice -f bin/plasmashell")

        with subtest("bob still gets a remote session"):
            code, body = login(server, "bob", "bobpw")
            assert code == 200 and body["status"] == "ok", (code, body)
            wait_for_plasma(server, "bob")
            wait_for_agent(server, "bob")
            _, stats, _ = rdp(server, token_for(server, "bob", "bobpw"), "bob", "/tmp/bob", seconds=5)
            assert not stats["uniform"], stats

        with subtest("once alice logs out locally, her remote login works"):
            server.succeed(f"loginctl terminate-session {local_id}")
            server.wait_until_succeeds("! pgrep -u alice", timeout=120)
            # SDDM would autologin again only on its next start; it shows the greeter now.
            code, body = login(server, "alice", "alicepw")
            assert code == 200 and body["status"] == "ok", (code, body)
            wait_for_plasma(server, "alice")
            assert len(plsrdp_sessions(server, "alice")) == 1

        assert_no_coredumps(server)
    finally:
        collect(server)
  '';
}
