{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  packages = with pkgs; [
    bash
    catatonit
    cni-plugins
    coreutils
    findutils
    git
    gnugrep
    gnused
    gnutar
    podman
    shadow
  ];

  services = foxDenLib.services;
  svcConfig = config.foxDen.services.forgejo-runner;
  containerHost = foxDenLib.hosts.getByName config svcConfig.containerHost;

  suffixes = [ "" ] ++ map (label: "-${label}") svcConfig.labels;
  images = [
    "ubuntu-26.04"
  ];
  mkImageRef = image: "git.foxden.network/foxden/runner-image:${image}";

  # /etc/containers entries are symlinks into /etc/static, which confinement hides,
  # so bind each one from its store path. Follows the nixpkgs layout (*.conf.d etc.).
  containersEtcBinds = lib.mapAttrsToList (_: entry: "${entry.source}:/etc/${entry.target}") (
    lib.filterAttrs (
      name: entry: entry.enable && lib.hasPrefix "containers/" name
    ) config.environment.etc
  );

  harmoniaBind = "[::]:1111";
  harmoniaConfig = (pkgs.formats.toml { }).generate "harmonia.toml" {
    bind = harmoniaBind;
    workers = 4;
    max_connection_rate = 256;
    priority = 30; # Ahead of cache.nixos.org (40)
  };

  mkDir = (
    dir: {
      directory = dir;
      user = "forgejo-runner";
      group = "forgejo-runner";
      mode = "u=rwx,g=,o=";
    }
  );

  podmanServiceBase = {
    confinement.packages = packages;
    path = [ "/run/wrappers" ] ++ packages;

    after = [ "network.target" ];
    wants = [ "network.target" ];

    serviceConfig = {
      Delegate = "cpu cpuset io memory pids";
      BindPaths = [
        "/run/user-podman-forgejo-runner:/run/user"
      ];
      BindReadOnlyPaths = containersEtcBinds ++ [
        "/run/wrappers/bin/newgidmap"
        "/run/wrappers/bin/newuidmap"
        "/usr/bin/env"
      ];
      PrivateTmp = true;
      PrivateUsers = false; # Podman rootless need subuid/subgid
      ProtectKernelTunables = false; # Otherwise podman can't remount /proc
      ProtectHostname = lib.mkOverride 30 false; # See above (uses mkForce, so we need even lower priority)
      ProtectControlGroups = "private"; # Otherwise cgroups for limits don't work
      User = "forgejo-runner";
      Group = "forgejo-runner";
      WorkingDirectory = "/var/lib/forgejo-runner";
      StateDirectory = "forgejo-runner";

      # memfd_create yields ENOENT under qemu-binfmt in d-in-d; block it.
      # Only alpine 3.23's apk uses it, and it falls back gracefully.
      SystemCallFilter = [ "~memfd_create" ];
      SystemCallErrorNumber = "EPERM";
    };
  };

  runnerConfigYaml = {
    log = {
      level = "info";
      job_level = "info";
    };
    runner = {
      file = ".runner";
      capacity = svcConfig.capacity;
      envs = { };
      env_file = ".env";
      timeout = "3h";
      shutdown_timeout = "3h";
      insecure = false;
      fetch_timeout = "5s";
      fetch_interval = "2s";
      report_interval = "1s";
      labels = builtins.concatLists (
        map (suffix: map (image: "${image}${suffix}:docker://${mkImageRef image}") images) suffixes
      );
    };
    cache = {
      enabled = true;
      port = 0;
      dir = "";
      external_server = "";
      secret = "";
      host = "";
      proxy_port = 0;
      actions_cache_url_override = "";
    };
    container = {
      options = lib.concatStringsSep " " foxDenLib.services.oci.options;
      network = "";
      enable_ipv6 = true;
      privileged = true;
      workdir_parent = "";
      valid_volumes = [ ];
      docker_host = "-";
      force_pull = true;
      force_rebuild = false;
    };
    host = {
      workdir_parent = "";
    };
  };
in
{
  options.foxDen.services.forgejo-runner = {
    containerHost = lib.mkOption {
      type = lib.types.str;
    };
    capacity = lib.mkOption {
      type = lib.types.ints.positive;
      default = 2;
      description = "The capacity of concurrent jobs the runner can handle.";
    };
    labels = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      defaultText = "[ ]";
      description = "The extra sub label(s) to use for the runner.";
    };
  }
  // services.mkOptions {
    name = "Forgejo runner server";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.make {
        name = "forgejo-runner";
        inherit svcConfig pkgs config;
      }).config
      (services.make {
        name = "podman-forgejo-runner";
        overrideHost = svcConfig.containerHost;
        devices = [
          "/dev/net/tun"
          "/dev/fuse"
        ];
        inherit svcConfig pkgs config;
      }).config
      (services.make {
        name = "podman-forgejo-runner-prune";
        overrideHost = svcConfig.containerHost;
        inherit svcConfig pkgs config;
      }).config
      (services.make {
        name = "podman-forgejo-runner-pull";
        overrideHost = svcConfig.containerHost;
        inherit svcConfig pkgs config;
      }).config
      (services.make {
        name = "forgejo-runner-harmonia";
        overrideHost = svcConfig.containerHost;
        inherit svcConfig pkgs config;
      }).config
      {
        users.users.forgejo-runner = {
          isSystemUser = true;
          group = "forgejo-runner";
          description = "Forgejo runner user";
          autoSubUidGidRange = true;
          home = "/var/lib/forgejo-runner";
        };
        users.groups.forgejo-runner = { };

        boot.kernelModules = [
          "fuse"
          "tun"
          "tap"
        ];

        sops.secrets."forgejo-runner-registration" = {
          owner = "forgejo-runner";
          group = "forgejo-runner";
          mode = "0400";
        };

        systemd.services.forgejo-runner = {
          confinement.packages = packages;
          path = packages;

          after = [ "podman-forgejo-runner.service" ];
          requires = [ "podman-forgejo-runner.service" ];

          serviceConfig = {
            ExecStart = "${pkgs.forgejo-runner}/bin/forgejo-runner daemon --config /var/lib/forgejo-runner/config.yml";
            ExecReload = "${pkgs.coreutils}/bin/kill -s HUP $MAINPID";
            ExecStartPre = [
              "-${pkgs.coreutils}/bin/chmod 600 /var/lib/forgejo-runner/.runner /var/lib/forgejo-runner/config.yml"
              "${pkgs.coreutils}/bin/cp --update=all /registration.json /var/lib/forgejo-runner/.runner"
              "${pkgs.coreutils}/bin/cp --update=all /config.yml /var/lib/forgejo-runner/config.yml"
              "${pkgs.coreutils}/bin/chmod 600 /var/lib/forgejo-runner/.runner"
            ];
            Environment = [
              "DOCKER_HOST=unix:///var/lib/forgejo-runner/podman.sock"
            ];
            BindReadOnlyPaths = containersEtcBinds ++ [
              "/usr/bin/env"
              "${pkgs.writers.writeYAML "config.yml" runnerConfigYaml}:/config.yml"
              "${config.sops.secrets."forgejo-runner-registration".path}:/registration.json"
            ];
            PrivateTmp = true;
            User = "forgejo-runner";
            Group = "forgejo-runner";
            WorkingDirectory = "/var/lib/forgejo-runner";
            StateDirectory = "forgejo-runner";
            Nice = 5;
            TimeoutStopSec = "15s";
          };

          wantedBy = [ "multi-user.target" ];
        };

        systemd.tmpfiles.rules = [
          "d /run/user-podman-forgejo-runner 0700 forgejo-runner forgejo-runner"
        ];

        systemd.services.podman-forgejo-runner-prune = lib.mkMerge [
          podmanServiceBase
          {
            serviceConfig = {
              Type = "oneshot";
              ExecStart = "${pkgs.podman}/bin/podman system prune --all --force --volumes --filter until=${toString (7 * 24)}h";
              Restart = "no";
              RemainAfterExit = false;
              Nice = 5;
            };
          }
        ];

        systemd.timers.podman-forgejo-runner-prune = {
          wantedBy = [ "timers.target" ];
          timerConfig = {
            OnCalendar = "weekly";
            RandomizedDelaySec = "6h";
            Persistent = true;
          };
        };

        # Jobs always pull (force_pull), so without this the first ones after an
        # image rebuild all wait minutes for the new image.
        systemd.services.podman-forgejo-runner-pull = lib.mkMerge [
          podmanServiceBase
          {
            after = [ "podman-forgejo-runner.service" ];
            requires = [ "podman-forgejo-runner.service" ];
            serviceConfig = {
              Type = "oneshot";
              # Through the service's socket, as the runner itself pulls
              ExecStart = map (
                image:
                "${pkgs.podman}/bin/podman --url unix:///var/lib/forgejo-runner/podman.sock pull --quiet ${mkImageRef image}"
              ) images;
              Restart = "no";
              RemainAfterExit = false;
            };
          }
        ];

        systemd.timers.podman-forgejo-runner-pull = {
          wantedBy = [ "timers.target" ];
          timerConfig = {
            OnCalendar = "*:0/15";
            RandomizedDelaySec = "2min";
          };
        };

        systemd.services.podman-forgejo-runner = lib.mkMerge [
          podmanServiceBase
          {
            serviceConfig = {
              Type = "exec";
              ExecStartPre = [
                # Runtime state outlives the service's netns, so stale
                # aardvark-dns configs break DNS after a restart. Wiping it
                # makes podman refresh as if after a reboot.
                "-${pkgs.findutils}/bin/find /run/user -mindepth 1 -delete"
                "${pkgs.podman}/bin/podman --log-level=info system migrate"
                "-${pkgs.podman}/bin/podman container prune --force"
                "-${pkgs.podman}/bin/podman network prune --force"
              ];
              ExecStart = "${pkgs.podman}/bin/podman --log-level=info system service --time=0 unix:///var/lib/forgejo-runner/podman.sock";
              ExecStop = "${pkgs.podman}/bin/podman stop --all --time 30";
              Nice = 5;
              TimeoutStopSec = "60s";
            };

            # Restarting the runner orphans its job containers and networks
            partOf = [ "forgejo-runner.service" ];

            wantedBy = [ "multi-user.target" ];
          }
        ];

        # Local substituter for job containers (host.docker.internal:1111).
        # Not services.harmonia: nix-cache may already use that on the same
        # machine. Follows the nixpkgs unit, minus what services.make and its
        # confinement already provide (private /tmp, /dev, users and mounts,
        # read-only chroot, kernel tunables/modules/cgroups, no new privileges
        # through the syscall filter).
        nix.settings.allowed-users = [ "forgejo-runner-harmonia" ];
        systemd.services.forgejo-runner-harmonia = {
          description = "harmonia binary cache service";

          requires = [ "forgejo-runner-harmonia.socket" ];
          after = [ "forgejo-runner-harmonia.socket" ];

          environment = {
            CONFIG_FILE = harmoniaConfig;
            SIGN_KEY_PATHS = "";
            HOME = "/run/forgejo-runner-harmonia";
          };

          serviceConfig = {
            ExecStart = lib.getExe pkgs.harmonia;
            User = "forgejo-runner-harmonia";
            Group = "forgejo-runner-harmonia";
            DynamicUser = true;
            Type = "notify";
            WatchdogSec = 15;
            Restart = "on-failure";
            UMask = "0066";
            RuntimeDirectory = "forgejo-runner-harmonia";
            BindReadOnlyPaths = [
              "/nix/store"
              "/nix/var/nix"
            ];
            SystemCallFilter = [
              "@system-service"
              "~@privileged"
              "~@resources"
            ];
            CapabilityBoundingSet = "";
            ProtectKernelLogs = true;
            ProtectClock = true;
            RestrictRealtime = true;
            MemoryDenyWriteExecute = true;
            ProcSubset = "pid";
            RestrictNamespaces = true;
            SystemCallArchitectures = "native";
            # accept(2) on the inherited fd is exempt from both restrictions
            RestrictAddressFamilies = [ "AF_UNIX" ];
            IPAddressDeny = "any";
            LockPersonality = true;
            LimitNOFILE = 65536;
            Nice = 5;
          };
        };
        # Harmonia is socket-activated, so only the listener needs the containers' netns.
        # The netns is an ordinary service (after basic.target), so the socket
        # can't be in sockets.target: that ordering cycle makes systemd drop the
        # netns job at boot, and the runner with it.
        systemd.sockets.forgejo-runner-harmonia = {
          description = "harmonia binary cache socket";
          wantedBy = [ "multi-user.target" ];
          unitConfig.DefaultDependencies = false;
          requires = [
            "sysinit.target"
            containerHost.unit
          ];
          bindsTo = [ containerHost.unit ];
          after = [
            "sysinit.target"
            containerHost.unit
          ];
          before = [ "shutdown.target" ];
          conflicts = [ "shutdown.target" ];
          socketConfig = {
            ListenStream = harmoniaBind;
            NetworkNamespacePath = containerHost.namespacePath;
          };
        };

        environment.persistence."/nix/persist/forgejo" = {
          hideMounts = true;
          directories = [
            (mkDir "/var/lib/forgejo-runner")
          ];
        };
      }
    ]
  );
}
