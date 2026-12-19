# Spike S7: keeping a taken-over local session off the monitors (docs/spikes/S7.md).
# Build with: nix build ./nix#plsrdp.spikes.s7-seat-guard -L ; artifacts land in ./result.
#
# A prototype "seat guard" (Python, root) puts its own text VT on the monitors, then
# locks VT switching (VT_LOCKSWITCH), and only switches back to the session after the
# session's user typed their password on it.
{ pkgs, lib, ... }:
let
  python = pkgs.python3.withPackages (p: [ p.python-pam ]);

  guard = pkgs.writeScript "spike-seat-guard" (
    "#!${python}/bin/python3\n" + builtins.readFile ./s7-guard.py
  );
in
{
  name = "spike-s7-seat-guard";
  globalTimeout = 1200;

  nodes.server =
    { lib, ... }:
    {
      imports = [ ../common.nix ];
      services.plsrdp.enable = lib.mkForce false;
      services.displayManager = {
        sddm.enable = true;
        sddm.wayland.enable = true;
        autoLogin = {
          enable = true;
          user = "alice";
        };
        defaultSession = "plasma";
      };
      virtualisation.qemu.options = [ "-vga none -device virtio-gpu-pci" ];
      virtualisation.memorySize = 6144;
      environment.systemPackages = [ pkgs.kbd ];
    };

  testScript = builtins.readFile ../lib.py + ''
    def alice_session():
        for s in user_sessions(server, "alice"):
            p = session_props(server, s["session"])
            if p["Type"] == "wayland" and p["State"] != "closing":
                return s["session"]
        return None

    def active(sid):
        return server.succeed(f"loginctl show-session {sid} -p Active --value").strip()

    def fgconsole():
        return int(server.succeed("fgconsole").strip())

    def start_guard(sid, *extra):
        server.succeed("systemctl reset-failed guard.service 2>/dev/null || true")
        server.succeed(f"systemd-run --unit=guard --property=Type=exec ${guard} alice {sid} {' '.join(extra)}")
        server.wait_until_succeeds("journalctl -b -u guard.service -o cat | grep -q 'holding VT'", timeout=30)

    def journal_mark():
        return server.succeed("date +'%Y-%m-%d %H:%M:%S'").strip()

    def screenshot(name):
        server.sleep(2)
        server.screenshot(name)

    try:
        with subtest("alice is logged in at the machine (autologin, tty1)"):
            retry(lambda _: alice_session() is not None, timeout_seconds=180)
            wait_for_plasma(server, "alice")
            sid = alice_session()
            alice_vt = fgconsole()
            assert active(sid) == "yes"
            server.log(f"alice: session {sid} on VT {alice_vt}; sysrq={server.succeed('cat /proc/sys/kernel/sysrq').strip()}")
            screenshot("1-local")

        with subtest("the guard takes the seat"):
            start_guard(sid)
            guard_vt = fgconsole()
            assert guard_vt != alice_vt, guard_vt
            retry(lambda _: active(sid) == "no", timeout_seconds=30)
            # Remote side unlocks it (the remote user logged in with the password).
            server.succeed(f"loginctl unlock-session {sid}")
            screenshot("2-guard")

        with subtest("nothing at the machine switches to the session"):
            for key in ["ctrl-alt-f1", "alt-f1", "ctrl-alt-f2", "alt-left", "alt-right", f"ctrl-alt-f{alice_vt}"]:
                server.send_key(key)
                server.sleep(1)
                assert fgconsole() == guard_vt, key
            server.execute(f"timeout 5 chvt {alice_vt}")
            server.execute(f"timeout 5 loginctl activate {sid}")
            server.sleep(2)
            assert fgconsole() == guard_vt
            assert active(sid) == "no"
            screenshot("3-after-attempts")

        with subtest("killing the guard keeps switching locked"):
            server.succeed("systemctl kill -s KILL guard.service")
            server.sleep(1)
            server.send_key(f"ctrl-alt-f{alice_vt}")
            server.execute(f"timeout 5 chvt {alice_vt}")
            server.sleep(2)
            assert fgconsole() == guard_vt
            assert active(sid) == "no"
            start_guard(sid, "--adopt")

        with subtest("a wrong password at the guard changes nothing"):
            server.sleep(1)
            server.send_chars("wrong\n")
            server.wait_until_succeeds("journalctl -b -u guard.service -o cat | grep -q 'wrong password'", timeout=30)
            assert fgconsole() == guard_vt
            assert active(sid) == "no"

        with subtest("alice's password at the guard brings her session back"):
            server.sleep(3)
            server.send_chars("alicepw\n")
            server.wait_until_succeeds("journalctl -b -u guard.service -o cat | grep -q 'handing the seat back'", timeout=30)
            retry(lambda _: active(sid) == "yes", timeout_seconds=30)
            assert fgconsole() == alice_vt
            server.sleep(5)
            screenshot("4-back")
            # KWin survived and has its monitor again.
            server.succeed("pgrep -u alice kwin_wayland")
            server.send_key("ctrl-alt-f3")
            server.sleep(2)
            assert fgconsole() == 3, "switching must work again"
            server.send_key(f"ctrl-alt-f{alice_vt}")
            server.sleep(2)

        with subtest("the session ending while guarded frees the seat"):
            start_guard(sid)
            guard_vt = fgconsole()
            server.succeed(f"loginctl terminate-session {sid}")
            server.wait_until_succeeds("journalctl -b -u guard.service -o cat | grep -q 'session is gone'", timeout=60)
            server.sleep(10)
            server.log(f"after logout: VT {fgconsole()}; sessions: {sessions(server)}")
            screenshot("5-after-logout")
            server.succeed("chvt 3")
            server.sleep(1)
            assert fgconsole() == 3

        with subtest("ctrl-alt-del on a text VT"):
            mark = journal_mark()
            server.send_key("ctrl-alt-delete")
            server.sleep(5)
            server.log(server.execute(f"journalctl --since '{mark}' -o cat | head -30")[1])
    finally:
        collect(server)
  '';
}
