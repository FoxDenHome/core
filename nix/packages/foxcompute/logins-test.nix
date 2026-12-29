# The hub, an agent and foxcompute-logins on one machine, with an agent (Claude) that
# claims it and logs in: nix build ./nix#foxcompute.tests.logins -L (needs KVM, not in CI)
{ pkgs }:
let
  hubConfig = pkgs.writers.writeJSON "hub.json" {
    listen_admin = "127.0.0.1:8180";
    listen_machine = "127.0.0.1:8181";
    public_url = "http://127.0.0.1:8180";
    state_file = "/var/lib/hub/state.json";
    agent_dir = "/var/empty";
    agent_token_file = "${pkgs.writeText "token" "secret"}";
    kanidm_url = "http://127.0.0.1:1"; # so only the key of the claim can log in
    ssh_users = [ "someone" ];
    limits = {
      servers = 1;
      hours = 1;
      hourly_price = 1;
      request_price = 1;
    };
  };
  meta = pkgs.writers.writeJSON "meta.json" {
    ssh = "127.0.0.1";
    logins = 3;
    login_port = 2300;
  };
  image = pkgs.dockerTools.buildImage {
    name = "test";
    tag = "latest";
    copyToRoot = [ pkgs.busybox ];
  };
in
pkgs.testers.runNixOSTest {
  name = "foxcompute-logins";
  # The internet, with a resolver
  nodes.internet = {
    networking.interfaces.eth1.ipv4.addresses = [
      {
        address = "203.0.113.2";
        prefixLength = 24;
      }
      {
        address = "1.1.1.1";
        prefixLength = 32;
      }
    ];
    networking.firewall.enable = false;
    services.dnsmasq = {
      enable = true;
      resolveLocalQueries = false;
      settings.address = "/site.example/203.0.113.2";
    };
    systemd.services.web = {
      wantedBy = [ "multi-user.target" ];
      serviceConfig.ExecStart = "${pkgs.python3}/bin/python3 -m http.server -d /var/empty 80";
    };
  };
  nodes.m =
    { lib, ... }:
    {
      imports = [ ../../modules/nixos/services/foxcompute-logins.nix ];
      options.foxDen.services.foxcompute-agent.enable = lib.mkOption { default = true; };
      config = {
        foxDen.services.foxcompute-agent.logins.count = 3;
        documentation.enable = false; # Python's fails to build now and then
        # A GPU without hardware, open to all users
        boot.kernelModules = [ "vgem" ];
        services.udev.extraRules = ''SUBSYSTEM=="drm", KERNEL=="renderD*", MODE="0666"'';
        virtualisation.cores = 4;
        virtualisation.memorySize = 3072;
        boot.kernel.sysctl."vm.panic_on_oom" = lib.mkForce 0;
        services.openssh.enable = true;
        networking.nftables.enable = true;
        environment.systemPackages = [
          pkgs.jq
          pkgs.python3
        ];
        virtualisation.podman.enable = true;
        nix.settings.experimental-features = [ "nix-command" ];
        # As in modules/nixos/sops.nix
        nix.extraOptions = "!include /run/secrets/nix-config";
        networking.interfaces.eth1.ipv4.addresses = [
          {
            address = "203.0.113.1";
            prefixLength = 24;
          }
        ];
        networking.defaultGateway = {
          address = "203.0.113.2";
          interface = "eth1";
        };
        # A service of the host that listens everywhere
        systemd.services.web = {
          wantedBy = [ "multi-user.target" ];
          serviceConfig.ExecStart = "${pkgs.python3}/bin/python3 -m http.server -d /var/empty 8282";
        };
        # What claims mustn't see, though any user of the host may
        systemd.tmpfiles.rules = [
          "d /nix/persist 0755 root root -"
          "d /mnt/data 0755 root root -"
          "d /run/secrets.d 0751 root keys -"
          "d /run/secrets.d/1 0751 root keys -"
          "f /run/secrets.d/1/nix-config 0400 root root -"
          "f /run/secrets.d/1/open 0444 root root - secret"
          "L /run/secrets - - - - /run/secrets.d/1"
          "f /usr/share/glvnd/egl_vendor.d/10_nvidia.json 0644 root root - {}"
          "f /usr/share/glvnd/egl_vendor.d/50_mesa.json 0644 root root - {}"
        ];
        systemd.services = {
          hub = {
            wantedBy = [ "multi-user.target" ];
            serviceConfig = {
              ExecStart = "${pkgs.foxcompute.hub}/bin/foxcompute-hub -config ${hubConfig}";
              StateDirectory = "hub";
            };
          };
          foxcompute-agent = {
            wantedBy = [ "multi-user.target" ];
            after = [ "hub.service" ];
            serviceConfig = {
              ExecStart = "${pkgs.foxcompute}/bin/foxcompute-agent -hub http://127.0.0.1:8181 -token-file ${pkgs.writeText "token" "secret"} -meta ${meta} -nvidia-smi ${pkgs.writeShellScript "nvidia-smi" "echo 'Fake, 1024, 0, 0'"} -disks /nix -orders /run/foxcompute-agent/orders.json -logins /run/foxcompute-logins/status.json -untrusted";
              DynamicUser = true;
              RuntimeDirectory = "foxcompute-agent";
              Restart = "always";
            };
          };
          # Uses all of the CPU
          busy.serviceConfig.ExecStart = "${pkgs.bash}/bin/bash -c 'for i in 1 2 3 4; do while :; do :; done & done; wait'";
        };
      };
    };
  testScript = ''
    import json, shlex, time

    start_all()
    m.wait_for_unit("multi-user.target")
    m.wait_for_open_port(8181)
    m.succeed("mkdir -p /root/.ssh; ssh-keygen -q -t ed25519 -N ''' -f /root/.ssh/id_ed25519")
    key = m.succeed("cat /root/.ssh/id_ed25519.pub").strip()
    admin = "curl -sf -H 'X-Preferred-Username: me' http://127.0.0.1:8180/api"
    token = json.loads(m.succeed(f"{admin}/tokens -d '{{\"name\":\"test\"}}'"))["token"]
    m.wait_until_succeeds(f"{admin}/state | jq -e '.nodes[0].online'")
    machine_name = m.succeed("hostname").strip()
    m.succeed(f"{admin}/nodes/{machine_name}/reserve -d '{{\"reserve\":{{\"threads\":0,\"memory_gb\":1.3}}}}'")

    def mcp(tool, **args):
        body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": tool, "arguments": args}})
        out = json.loads(m.succeed(
            f"curl -sf http://127.0.0.1:8181/mcp -H 'Authorization: Bearer {token}' -H 'Content-Type: application/json' "
            f"-H 'Accept: application/json, text/event-stream' -d {shlex.quote(body)}"))["result"]
        assert not out.get("isError"), out
        return out["structuredContent"]

    def claim(memory=0.5, minutes=60, threads=1, **limits):
        start = time.time()
        g = mcp("claim_compute", agent="a", purpose="p", threads=threads, memory_gb=memory, minutes=minutes, ssh_key=key, **limits)
        assert "ssh" in g, g
        print(f"RESULT login after {time.time() - start:.1f}s: {g['ssh']}")
        m.succeed(f"echo {shlex.quote(g['known_hosts'])} >> /root/.ssh/known_hosts")
        return g

    def sh(g, command):
        return g["ssh"].replace("ssh ", "ssh -n -o BatchMode=yes -o StrictHostKeyChecking=yes ", 1) + " " + shlex.quote(command)

    def gone(user, uid):
        m.wait_until_fails(f"pgrep -U {uid}", timeout=30)
        m.wait_until_fails(f"test -e /nix/foxcompute/{user[-1]}", timeout=30)

    def awake():
        return "sleep" in m.succeed("busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager BlockInhibited")

    def enable(on):
        m.succeed(f"{admin}/nodes/{machine_name}/settings -d '{{\"enabled\":{json.dumps(on)}}}'")

    with subtest("a machine that is available stays awake"):
        retry(lambda _: awake(), timeout_seconds=30)
        enable(False)
        retry(lambda _: not awake(), timeout_seconds=30)

    with subtest("work that is only announced keeps the machine awake"):
        local = mcp("announce_local_work", agent="a", purpose="p", node=machine_name, threads=1, memory_gb=0.1, minutes=60)
        retry(lambda _: awake(), timeout_seconds=30)
        mcp("release_claim", claim_id=local["claim"]["id"])
        retry(lambda _: not awake(), timeout_seconds=30)
    enable(True)

    one = claim(threads=2)
    retry(lambda _: awake(), timeout_seconds=30)
    with subtest("the login"):
        out = m.succeed(sh(one, "id; pwd; nproc; nice; cat /proc/self/cgroup /proc/self/oom_score_adj; echo $XDG_RUNTIME_DIR $FOXCOMPUTE_CLAIM; nix --version; df --output=fstype,target /tmp /dev/shm; nix --extra-experimental-features nix-command config show cores"))
        print("RESULT", out)
        for want in ["uid=60801(foxcompute-1)", "/nix/foxcompute/1/home", "/foxcompute.slice/foxcompute-claim-1.service", one["claim"]["id"], "nix (Nix)"]:
            assert want in out, want
        m.succeed("echo hi > /root/file", f"</dev/null scp {one['ssh'].replace('ssh -p', '-P').rsplit(' ', 1)[0]} -o BatchMode=yes /root/file {one['ssh'].rsplit(' ', 1)[1]}:", sh(one, "grep hi file"))
        m.succeed(sh(one, "nix-store --add file"))

    with subtest("what it can't do"):
        two = claim()
        m.fail(sh(two, "ls /nix/foxcompute/1/home"))
        m.fail(sh(two, "cat /run/foxcompute-logins/1/host_key"))
        m.fail(sh(two, "touch /nix/foxcompute/x"))
        m.fail(sh(two, "ls /root || ls /home"))
        m.fail(sh(two, "systemd-run --user true || systemd-run true || busctl list"))
        m.fail(sh(two, "echo max > /sys/fs/cgroup/foxcompute.slice/foxcompute-claim-2.service/memory.max"))
        m.fail(sh(two, "echo $$ > /sys/fs/cgroup/user.slice/cgroup.procs"))
        m.succeed(sh(two, "mkdir -m 700 .ssh && ssh-keygen -q -t ed25519 -N ''' -f .ssh/k && cat .ssh/k.pub > .ssh/authorized_keys"))
        m.fail(sh(two, "ssh -o StrictHostKeyChecking=no -o BatchMode=yes -i .ssh/k foxcompute-2@127.0.0.1 true"))
        # the other claim's login, with a key of this one
        m.fail(sh(two, "ssh -p 2301 -o StrictHostKeyChecking=no -o BatchMode=yes -i .ssh/k foxcompute-1@127.0.0.1 true"))
        m.fail(sh(two, "head -c 1G /dev/zero | tail"))
        m.succeed(sh(two, "true"))  # only that was killed

    with subtest("what it can't see"):
        for path in ["/nix/persist", "/mnt", "/var/lib"]:
            m.succeed(f"runuser -u foxcompute-2 -- ls {path}")
            m.fail(sh(two, f"ls {path}"))
        m.succeed("runuser -u foxcompute-2 -- pgrep -f foxcompute-agent")
        m.fail(sh(two, "pgrep -f foxcompute-agen[t]"))
        m.fail(sh(two, "ls /proc/1"))
        assert m.succeed(sh(two, "ls /run/wrappers/bin")).split() == ["newgidmap", "newuidmap"]
        print("RESULT", m.succeed(sh(two, "grep -E 'NoNewPrivs|CapBnd|Seccomp:' /proc/self/status")))
        m.succeed("${pkgs.python3}/bin/python3 -c 'import socket; socket.socket(socket.AF_ALG, socket.SOCK_SEQPACKET)'")
        m.fail(sh(two, "${pkgs.python3}/bin/python3 -c 'import socket; socket.socket(socket.AF_ALG, socket.SOCK_SEQPACKET)'"))
        m.fail(sh(two, "${pkgs.python3}/bin/python3 -c 'import socket; socket.socket(socket.AF_UNIX).connect(\"/run/systemd/io.systemd.Manager\")'"))
        # but what it needs works
        m.succeed(sh(two, "getent passwd foxcompute-2 && ps aux && unshare -Urmpf --mount-proc true && unshare -Urn ip link set lo up"))

    with subtest("the host's secrets are gone, and its nix.conf works without them"):
        assert "nix-command" in m.succeed(sh(two, "nix config show experimental-features"))
        m.succeed("runuser -u nobody -- cat /run/secrets/open")
        m.fail(sh(two, "cat /run/secrets/open"))
        m.fail(sh(two, "touch /run/secrets.d/x"))
        assert m.succeed(sh(two, "ls -A /run/secrets.d")).strip() == ""

    with subtest("GPUs only for claims that ask for them"):
        m.succeed("test -c /dev/dri/renderD128", "stat -c %a /dev/dri/renderD128 | grep 666")
        m.fail(sh(two, "ls /dev/dri"))
        m.succeed(sh(two, "test -r /dev/fuse && : < /dev/fuse && : < /dev/net/tun"))
        # not even through another node of the same device
        major, minor = [int(n, 16) for n in m.succeed("stat -c '%t %T' /dev/dri/renderD128").split()]
        m.succeed(f"mknod -m 666 /nix/foxcompute/2/home/gpu c {major} {minor}", "mknod -m 666 /nix/foxcompute/2/home/null c 1 3")
        m.succeed("runuser -u foxcompute-2 -- sh -c ': < /nix/foxcompute/2/home/gpu'")
        m.succeed(sh(two, ": < null"))
        m.fail(sh(two, ": < gpu"))
        gpu = claim(memory=0.1, gpu=True)
        m.succeed(sh(gpu, ": < /dev/dri/renderD128"))
        # NVIDIA's EGL crashes without its devices
        egl = "/usr/share/glvnd/egl_vendor.d"
        m.fail(sh(two, f"cat {egl}/10_nvidia.json"))
        m.succeed(sh(two, f"cat {egl}/50_mesa.json"), sh(gpu, f"cat {egl}/10_nvidia.json"))
        # and no other devices
        major, minor = [int(n, 16) for n in m.succeed("stat -c '%t %T' /dev/vda").split()]
        m.succeed(f"mknod -m 666 /nix/foxcompute/3/home/disk b {major} {minor}")
        m.succeed("runuser -u foxcompute-3 -- sh -c ': < /nix/foxcompute/3/home/disk'")
        m.fail(sh(gpu, ": < disk"))
        assert "render" in m.succeed(sh(gpu, "id"))
        mcp("release_claim", claim_id=gpu["claim"]["id"])
        gone("foxcompute-3", 60803)

    with subtest("limits, with some leeway"):
        def limits(slot):
            d = f"/sys/fs/cgroup/foxcompute.slice/foxcompute-claim-{slot}.service"
            return m.succeed(f"cd {d}; cat cpu.max cpu.weight memory.max memory.swap.max").split()
        mb = 1024 * 1024
        assert limits(1) == ["300000", "100000", "20", str(640 * mb), "0"], limits(1)
        assert limits(2) == ["150000", "100000", "10", str(640 * mb), "0"], limits(2)
        m.succeed(sh(two, "head -c 540M /dev/zero | tail -c 540M | wc -c"))
        # A claim that takes the memory that was left takes the leeway back, from what runs
        m.succeed(sh(two, "nohup sh -c 'head -c 580M /dev/zero | tail -c 580M | (sleep 7776; cat)' >/dev/null 2>&1 &"))
        m.sleep(5)
        m.succeed("pgrep -U 60802 -x tail")
        # all that wasn't requested yet
        extra = claim(memory=mcp("list_compute")["nodes"][0]["free"]["memory_gb"])
        m.sleep(3)
        assert 512 * mb <= int(limits(2)[3]) < 575 * mb, limits(2)
        # The kernel looks at the limit when something is allocated, and kills the biggest
        m.execute(sh(two, "head -c 100M /dev/zero | tail -c 100M | wc -c"))
        m.wait_until_fails("pgrep -U 60802 -x tail", timeout=30)
        m.succeed(sh(two, "true"))
        mcp("release_claim", claim_id=extra["claim"]["id"])
        m.wait_until_succeeds(f"grep -x {640 * mb} /sys/fs/cgroup/foxcompute.slice/foxcompute-claim-2.service/memory.max", timeout=30)

    with subtest("rootless containers"):
        print("RESULT podman", m.succeed(sh(two, "podman load -q -i ${image} && podman run --rm --network=none localhost/test:latest /bin/sh -c 'id -u; echo from a container' 2>&1")))
        m.succeed(sh(two, "podman run -d --network=none localhost/test:latest /bin/sleep 7777"))
        m.succeed("pgrep -f '^/bin/sleep 7777'", "grep -q foxcompute.slice /proc/$(pgrep -of '^/bin/sleep 7777')/cgroup")

    with subtest("restarting everything of ours keeps the logins"):
        m.succeed(sh(one, "nohup sleep 9999 >/dev/null 2>&1 &"))
        m.systemctl("restart foxcompute-logins foxcompute-agent hub")
        m.sleep(15)
        assert awake()
        m.succeed("pgrep -U 60801 sleep", sh(one, "test -e file"))

    with subtest("everything else goes first"):
        def used(cgroup):
            return int(m.succeed(f"grep usage_usec /sys/fs/cgroup/{cgroup}/cpu.stat").split()[1])
        m.succeed(sh(one, "for i in 1 2; do nohup sh -c \"while :; do :; done\" >/dev/null 2>&1 & done"))
        m.succeed("systemctl start busy")
        m.sleep(3)
        a, b = used("foxcompute.slice"), used("system.slice/busy.service")
        m.sleep(10)
        a, b = used("foxcompute.slice") - a, used("system.slice/busy.service") - b
        m.succeed("systemctl stop busy")
        print(f"RESULT share of the CPU: {100 * a / (a + b):.1f}%")
        assert a < 0.05 * (a + b)

    with subtest("nothing is left"):
        m.succeed(sh(one, "setsid nohup sleep 9999 >/dev/null 2>&1 & echo x > /tmp/left; echo x > /dev/shm/left; ipcmk -M 1000"))
        # files and processes of subordinate UIDs
        m.succeed(sh(one, "PATH=/run/wrappers/bin:$PATH unshare --user --map-auto --map-root-user sh -c 'mkdir -m 700 d && touch d/f && chown -R 1234 d && (setsid nohup sleep 8888 >/dev/null 2>&1 &)'"))
        print("RESULT", m.succeed("ls -ln /nix/foxcompute/1/home"))
        m.succeed("pgrep -f 'sleep 8888'")
        mcp("release_claim", claim_id=one["claim"]["id"])
        gone("foxcompute-1", 60801)
        m.fail("pgrep -f 'sleep 8888'")
        m.fail("ls /tmp/left || ls /dev/shm/left")
        assert "60801" not in m.succeed("ipcs -m -c") and "foxcompute-1" not in m.succeed("ipcs -m -c")
        assert m.succeed("find / -xdev \\( -uid 60801 -o -uid +99999 \\) -not -path '/proc/*' 2>/dev/null; true").strip() == ""
        m.fail(sh(one, "true"))
        m.succeed(sh(two, "true"))
        three = claim()
        assert three["claim"]["slot"] == 1
        assert limits(1)[0] == "150000", limits(1)  # not those of the last claim there
        m.fail(sh(three, "test -e file"))

    with subtest("the script for people"):
        script = f"FOXCOMPUTE_HUB=http://127.0.0.1:8181 FOXCOMPUTE_TOKEN={token} python3 ${../../../foxcompute/claim.py} --cpu 1 --ram 0.1"
        def claims():
            return [c["purpose"] for c in mcp("list_compute")["nodes"][0].get("claims", [])]
        before = claims()
        out = m.succeed(f"{script} --time 5m --gpu -- 'id -un; test -c /dev/dri/renderD128 && echo has a GPU' </dev/null")
        assert "foxcompute-3" in out and "has a GPU" in out, out
        assert claims() == before
        # With a key of one's own, and the exit code of the command
        code, out = m.execute(f"{script} --key /root/.ssh/id_ed25519 -- 'ls /dev/dri || exit 7' </dev/null")
        assert code == 7, (code, out)
        # Stopping it releases the claim, too
        m.succeed(f"systemd-run --unit=by-hand -E PATH=$PATH -E HOME=/root sh -c {shlex.quote('exec env ' + script + ' --purpose stopped -- sleep 7774')}")
        m.wait_until_succeeds("pgrep -U 60803 sleep", timeout=60)
        assert "stopped" in claims()
        m.succeed("systemctl stop by-hand")
        assert claims() == before
        gone("foxcompute-3", 60803)
        m.fail("ls -d /tmp/foxcompute-*")
        # The API's documentation
        m.succeed("curl -sf http://127.0.0.1:8181/v1/openapi.json | jq -e '.paths[\"/v1/claims\"].post'")

    with subtest("untrusted claims have the internet, and nothing else"):
        internet.wait_for_open_port(80)
        lan = internet.succeed("ip -4 -o addr show eth1 | grep -o '192.168[0-9.]*' | head -1").strip()
        get = "curl -s -o /dev/null --max-time 4 http://"
        local = ["127.0.0.1:8282", "127.0.0.1:8181", "203.0.113.1:8282", lan]
        for host in local:
            m.succeed(sh(two, get + host))
        bad = claim(memory=0.3, untrusted=True)
        assert bad["claim"]["slot"] == 3
        for host in [*local, "10.0.2.2:8282", "10.0.2.15:8282"]:
            m.fail(sh(bad, get + host))
        # by address, by name, and over UDP
        m.succeed(sh(bad, get + "203.0.113.2"), sh(bad, get + "site.example"))
        print("RESULT", m.succeed(sh(bad, "ip addr; cat /etc/resolv.conf; ls -la /run /run/foxcompute-logins")))
        # not with a network it is root of, either
        m.fail(sh(bad, "unshare -Ur sh -c 'ip addr add 192.168.1.77/24 dev eth1 || ip route add default via 127.0.0.1'"))
        # nor through the host's services
        m.succeed(sh(two, "nix store info --store daemon"))
        m.fail(sh(bad, "nix store info --store daemon"))
        m.fail(sh(bad, "ls /run/nscd || ls /run/systemd || ls /nix/var/nix/daemon-socket"))
        m.fail(sh(bad, "${pkgs.python3}/bin/python3 -c 'import socket; socket.socket(socket.AF_VSOCK)'"))
        m.fail(sh(bad, "ping -c1 -W2 " + lan))
        # What it is for works
        m.succeed(sh(bad, "id -un | grep foxcompute-3; test -w $XDG_RUNTIME_DIR; getent passwd foxcompute-3"))
        print("RESULT", m.succeed(sh(bad, "nix store add /etc/hostname && nix store info && ls ~/.nix-store")))
        print("RESULT podman", m.succeed(sh(bad, "podman load -q -i ${image} && podman run --rm localhost/test:latest /bin/sh -c 'wget -q -O /dev/null http://203.0.113.2/ && echo container has the internet' 2>&1")))
        m.fail(sh(bad, "podman run --rm localhost/test:latest wget -T 4 -q -O /dev/null http://" + lan))
        # It stays that way over a restart of ours, and ends like the others
        m.systemctl("restart foxcompute-logins")
        m.sleep(8)
        m.succeed(sh(bad, get + "site.example"))
        m.fail(sh(bad, get + "127.0.0.1:8282"))
        mcp("release_claim", claim_id=bad["claim"]["id"])
        gone("foxcompute-3", 60803)
        m.fail("test -e /run/netns/foxcompute-3")
        assert m.succeed("systemctl list-units --all --no-legend 'foxcompute-net-*' 'foxcompute-ssh-*'").strip() == ""
        # Without the filter there is no network at all
        m.fail("${pkgs.foxcompute}/bin/foxcompute-logins -check-blocked")
        out_ = m.succeed(f"{script} --untrusted -- '{get}site.example && echo through the script' </dev/null")
        assert "through the script" in out_
        gone("foxcompute-3", 60803)

    with subtest("disabling the machine leaves them, until they are ended"):
        m.succeed(f"{admin}/nodes/{machine_name}/settings -d '{{\"enabled\":false}}'")
        m.sleep(5)
        m.succeed(sh(two, "true"), sh(three, "true"))
        for g in [two, three]:
            m.succeed(f"{admin}/claims/{g['claim']['id']}/release -d '{{}}'")
        gone("foxcompute-1", 60801)
        gone("foxcompute-2", 60802)
        m.fail("pgrep -f '^/bin/sleep 7777'")
        m.succeed(f"{admin}/nodes/{machine_name}/settings -d '{{\"enabled\":true}}'")

    with subtest("limits add up to more than there is, requests are safe"):
        def hold(g, mb):
            m.succeed(sh(g, f"nohup sh -c 'head -c {mb}M /dev/zero | tail -c {mb}M | (sleep 7775; cat)' >/dev/null 2>&1 &"))
            m.sleep(5)
        def held(g):
            return m.execute(f"pgrep -U {60800 + g['claim']['slot']} -x tail")[0] == 0
        safe = claim(memory=0.6)
        bursts = [claim(memory=0.1, limit_memory_gb=100, limit_threads=3) for _ in range(2)]
        slots = [g["claim"]["slot"] for g in bursts]
        m.sleep(3)
        everything = int(m.succeed("cat /sys/fs/cgroup/foxcompute.slice/memory.max"))
        print("RESULT", everything // mb, [limits(s) for s in slots])
        assert sum(int(limits(s)[3]) for s in slots) + 614 * mb > everything
        assert all(limits(s)[0] == "300000" for s in slots)
        hold(safe, 500)
        hold(bursts[0], 500)
        assert held(safe) and held(bursts[0])
        hold(bursts[1], 700)
        print("RESULT", m.succeed("cat /sys/fs/cgroup/foxcompute.slice/memory.events"))
        assert held(safe)
        assert not (held(bursts[0]) and held(bursts[1]))
        for g in [safe, *bursts]:
            mcp("release_claim", claim_id=g["claim"]["id"])
            gone(f"foxcompute-{g['claim']['slot']}", 60800 + g["claim"]["slot"])

    with subtest("a claim ends on time without the hub"):
        claim(minutes=1)
        enable(False)  # or it would stay awake a few minutes longer
        m.sleep(5)
        m.succeed("systemctl stop hub")
        assert awake()
        m.sleep(75)
        gone("foxcompute-1", 60801)
        assert not awake()
  '';
}
