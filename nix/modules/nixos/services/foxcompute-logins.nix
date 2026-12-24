# The logins of the claims agents have on this host (foxcompute/internal/logins): each gets
# a user from a pool, with subordinate UIDs, and an SSH server in a unit of its own, which
# has the claim's limits and only gets the CPU time everything else leaves. When the claim
# ends, the unit is stopped and the home deleted.
{
  pkgs,
  lib,
  config,
  ...
}:
let
  cfg = config.foxDen.services.foxcompute-agent.logins;
  users = map (slot: "foxcompute-${toString slot}") (lib.range 1 cfg.count);
  ports = "${toString (cfg.port + 1)}-${toString (cfg.port + cfg.count)}";
in
{
  options.foxDen.services.foxcompute-agent.logins = with lib.types; {
    enable = lib.mkOption {
      type = bool;
      default = config.foxDen.services.foxcompute-agent.enable;
      description = "Make a login for every claim on this host";
    };
    count = lib.mkOption {
      type = ints.between 1 99;
      default = 16;
      description = "How many claims can be on this host at a time";
    };
    port = lib.mkOption {
      type = port;
      default = 2300;
      description = "Login N has the SSH port N above this one";
    };
    dir = lib.mkOption {
      type = str;
      # / is in memory
      default = "/nix/foxcompute";
      description = "Where the homes are while their claims last";
    };
  };

  config = lib.mkIf cfg.enable {
    users.groups = lib.genAttrs (users ++ [ "foxcompute-claims" ]) (_: { });
    users.users = lib.listToAttrs (
      lib.imap1 (slot: name: {
        inherit name;
        value = {
          isSystemUser = true;
          uid = 60800 + slot; # in a range systemd leaves unused
          group = name;
          extraGroups = [ "foxcompute-claims" ];
          home = "${cfg.dir}/${toString slot}/home";
          shell = pkgs.bashInteractive;
          autoSubUidGidRange = true; # for rootless containers
        };
      }) users
    );
    nix.settings.allowed-users = [ "@foxcompute-claims" ];

    # An agent could put a key into its home, and log in outside of its unit
    services.openssh.settings.DenyUsers = users;

    networking.firewall.extraInputRules = ''
      ip saddr { 10.0.0.0/8, 192.168.0.0/16 } tcp dport ${ports} accept
      ip6 saddr fc00::/7 tcp dport ${ports} accept
    '';

    systemd.slices.foxcompute = {
      description = "Work of agents, behind everything else";
      # nice only counts within a cgroup, so this has to be next to system.slice and user.slice
      sliceConfig = {
        CPUWeight = "idle";
        IOWeight = 1;
      };
    };

    systemd.services.foxcompute-logins = {
      description = "Makes and removes the logins of agents' claims";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" ];
      path = [
        config.programs.ssh.package
        config.systemd.package
      ];
      serviceConfig = {
        # The logins are units of their own, and stay when this restarts
        ExecStart = lib.escapeShellArgs [
          (lib.getExe' pkgs.foxcompute "foxcompute-logins")
          "-slots"
          cfg.count
          "-port"
          cfg.port
          "-dir"
          cfg.dir
          "-sshd"
          "${config.programs.ssh.package}/bin/sshd"
          "-gpu-groups"
          "render,video"
        ];
        Restart = "always";
        RestartSec = 5;

        # It is root to make other users' files and units
        CapabilityBoundingSet = [
          "CAP_CHOWN"
          "CAP_DAC_OVERRIDE"
          "CAP_FOWNER"
        ];
        NoNewPrivileges = true;
        PrivateDevices = true;
        PrivateTmp = true;
        ProtectClock = true;
        ProtectControlGroups = true;
        ProtectHome = true;
        ProtectKernelLogs = true;
        ProtectKernelModules = true;
        ProtectKernelTunables = true;
        ProtectSystem = "strict";
        ReadWritePaths = [
          cfg.dir
          "/run"
        ];
        RestrictAddressFamilies = [
          "AF_INET"
          "AF_UNIX"
        ];
        RestrictNamespaces = true;
        SystemCallArchitectures = "native";
      };
    };
    systemd.tmpfiles.rules = [ "d ${cfg.dir} 0755 root root -" ];
  };
}
