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
  # What claims can't see or use here, besides what foxcompute-logins keeps from them on
  # any machine (internal/logins/systemd.go). install.sh does the same elsewhere.
  properties = [
    # Data of the host's services and people, much of which any user may read.
    # /nix/persist also has what ProtectHome hides.
    "InaccessiblePaths=${
      lib.concatMapStringsSep " " (path: "-${path}") [
        "/nix/persist"
        "/var/lib"
        "/var/log"
        "/var/cache"
        "/mnt"
        "/media"
        "/srv"
        "/boot"
      ]
    }"
    # Of the setuid programs only those that rootless containers need
    "TemporaryFileSystem=/run/wrappers:mode=0755"
    "BindReadOnlyPaths=-/run/wrappers/bin/newuidmap -/run/wrappers/bin/newgidmap"
    # Those get their rights from file capabilities, so even a hole in one gives no more than
    # this (SETPCAP is for NixOS's wrapper), and they don't need to see processes of others,
    # whose command lines may have secrets. Neither is in install.sh, as other distributions
    # have them setuid root, which fails with either. In a user namespace of its own a claim
    # still has all capabilities.
    "CapabilityBoundingSet=CAP_SETUID CAP_SETGID CAP_SETPCAP"
    "ProtectProc=invisible"
    # No rare ones, which the kernel would load modules for. NETLINK and PACKET are for
    # networks in containers, VSOCK is for VMs. Not in install.sh: older versions of
    # systemd set NoNewPrivileges along with it, which breaks rootless containers.
    "RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK AF_PACKET AF_VSOCK"
  ];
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
    untrusted = lib.mkOption {
      type = bool;
      default = true;
      description = "Take claims for untrusted code, which are kept off the host's network and the LAN";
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
        pkgs.iproute2 # for the networks of untrusted claims
      ];
      serviceConfig = {
        # The logins are units of their own, and stay when this restarts
        ExecStart =
          lib.escapeShellArgs [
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
          ]
          + lib.optionalString cfg.untrusted " -pasta ${pkgs.passt}/bin/pasta -socket-proxy ${config.systemd.package}/lib/systemd/systemd-socket-proxyd"
          + lib.concatMapStrings (p: " -property ${lib.escapeShellArg p}") properties;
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
          "AF_NETLINK" # the host's own addresses
          "AF_UNIX"
        ];
        RestrictNamespaces = true;
        SystemCallArchitectures = "native";
      };
    };
    systemd.tmpfiles.rules = [ "d ${cfg.dir} 0755 root root -" ];
  };
}
