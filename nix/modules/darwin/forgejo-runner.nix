# A Forgejo runner whose jobs run on the Mac itself (`runs-on: macos`), as a user of their
# own. macOS has no containers, so unlike on the Linux runners (modules/nixos/services/forgejo/
# runner.nix) nothing cleans up after a job but the runner itself, and jobs can see each other.
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.foxDen.services.forgejo-runner;
  user = "forgejo-runner";
  home = "/var/lib/forgejo-runner";
  registration = config.sops.secrets."forgejo-runner-registration".path;

  runnerConfig = pkgs.writers.writeYAML "forgejo-runner.yml" {
    log = {
      level = "info";
      job_level = "info";
    };
    runner = {
      file = ".runner";
      inherit (cfg) capacity;
      timeout = "3h";
      shutdown_timeout = "1m";
      labels = map (label: "${label}:host") cfg.labels;
    };
    cache.enabled = true;
    host.workdir_parent = "${home}/work";
  };

  # The Linux runners are in a VLAN of their own. The Mac is in the LAN, so its firewall
  # keeps jobs from everything there but git and DNS. Nix's build users, too: downloads by
  # fixed-output derivations have the network, and jobs can start those.
  # Below com.apple/, as macOS's own pf.conf evaluates all anchors there, and updates of
  # macOS replace that file.
  anchor = "com.apple/foxden-forgejo-runner";
  firewallRules = pkgs.writeText "forgejo-runner.pf" (
    ''
      table <foxden_lan> const { 10.0.0.0/8, 100.64.0.0/10, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, fc00::/7, fe80::/10 }
    ''
    +
      lib.concatMapStrings
        (who: ''
          pass out quick proto { tcp udp } from any to ${cfg.dns} port 53 ${who} keep state
          pass out quick proto tcp from any to ${cfg.git} port { 22 443 } ${who} keep state
          block return out quick proto { tcp udp } from any to <foxden_lan> ${who}
        '')
        [
          "user ${user}"
          "group nixbld"
        ]
  );
  firewallReady = "/run/foxden-forgejo-runner-firewall";
in
{
  options.foxDen.services.forgejo-runner = with lib.types; {
    enable = lib.mkEnableOption "Forgejo runner";
    capacity = lib.mkOption {
      type = ints.positive;
      default = 2;
      description = "Jobs at the same time";
    };
    labels = lib.mkOption {
      type = listOf str;
      default = [
        "macos"
        "macos-arm64"
      ];
      description = "What runs-on names it by";
    };
    dns = lib.mkOption {
      type = str;
      default = "10.2.0.1";
      description = "DNS server jobs may use";
    };
    git = lib.mkOption {
      type = str;
      default = "10.2.11.13";
      description = "Address of git.foxden.network";
    };
  };

  config = lib.mkIf (cfg.enable && config.foxDen.sops.available) {
    users.knownUsers = [ user ];
    users.knownGroups = [ user ];
    users.groups.${user} = {
      gid = 541;
      description = "Forgejo runner";
    };
    users.users.${user} = {
      uid = 541;
      gid = 541;
      description = "Forgejo runner";
      inherit home;
      createHome = true;
      shell = "/bin/bash";
    };

    sops.secrets."forgejo-runner-registration".owner = user;

    # Rules in anchors are gone after a reboot
    launchd.daemons.forgejo-runner-firewall = {
      script = ''
        set -euo pipefail
        /sbin/pfctl -a ${anchor} -f ${firewallRules}
        # -E counts who needs it, so only once
        if ! /sbin/pfctl -s info 2>/dev/null | /usr/bin/grep -q '^Status: Enabled'; then
          /sbin/pfctl -E
        fi
        /usr/bin/touch ${firewallReady}
      '';
      serviceConfig = {
        RunAtLoad = true;
        KeepAlive.SuccessfulExit = false;
        # In case something else turns it off
        StartInterval = 60;
        StandardErrorPath = "/var/log/forgejo-runner-firewall.log";
      };
    };

    launchd.daemons.forgejo-runner = {
      # macOS's own tools first, except for what it doesn't have
      environment = {
        HOME = home;
        LANG = "en_US.UTF-8";
        PATH =
          "/usr/bin:/bin:/usr/sbin:/sbin:"
          + lib.makeBinPath [
            config.nix.package
            pkgs.git-lfs
            pkgs.jq
            # Actions are JavaScript
            pkgs.nodejs
            pkgs.uv
          ];
      };
      script = ''
        set -euo pipefail
        umask 077
        # No jobs without the firewall, or before /run has the secret
        /bin/wait4path ${firewallReady}
        /bin/wait4path ${registration}
        mkdir -p ${home}/work
        cd ${home}
        install -m 600 ${registration} .runner
        exec ${lib.getExe pkgs.forgejo-runner} daemon --config ${runnerConfig}
      '';
      serviceConfig = {
        UserName = user;
        GroupName = user;
        # A security session of its own, for keychains
        SessionCreate = true;
        RunAtLoad = true;
        KeepAlive = true;
        ThrottleInterval = 10;
        ExitTimeOut = 90;
        Nice = 5;
        StandardOutPath = "/var/log/forgejo-runner.log";
        StandardErrorPath = "/var/log/forgejo-runner.log";
      };
    };

    environment.etc."newsyslog.d/foxden.conf".text = ''
      # logfile                       owner:group                 mode count size(KB) when flags
      /var/log/forgejo-runner.log     ${user}:${user}             640  3     10240    *    NJ
    '';
  };
}
