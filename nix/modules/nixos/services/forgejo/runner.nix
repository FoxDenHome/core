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

  # The job containers of the `nix` label mount the host's store and build
  # through a Nix daemon of their own (below)
  nixImage = pkgs.forgejo-runner-image;
  nixImageRef = "${nixImage.imageName}:${nixImage.imageTag}";
  nixDaemonDir = "/run/forgejo-runner-nix-daemon";

  loadNixImage = "${pkgs.podman}/bin/podman --url unix:///var/lib/forgejo-runner/podman.sock load --quiet --input ${nixImage}";

  # /etc/nix/nix.conf's settings, except who may use it, and without
  # nix-cache's ccache directory, which jobs could poison
  nixDaemonConfig = pkgs.writeTextDir "nix.conf" (
    lib.concatStrings (
      lib.mapAttrsToList
        (name: value: ''
          ${name} = ${
            if lib.isList value then
              lib.concatMapStringsSep " " toString value
            else if lib.isBool value then
              lib.boolToString value
            else
              toString value
          }
        '')
        (
          lib.filterAttrs (_: value: value != null) (
            removeAttrs config.nix.settings [
              "extra-sandbox-paths"
              "sandbox-paths"
            ]
          )
          // {
            allowed-users = [ "forgejo-runner" ];
            trusted-users = [ "root" ];
            # CI fills the store faster than the monthly GC empties it
            min-free = 50 * 1024 * 1024 * 1024;
            max-free = 100 * 1024 * 1024 * 1024;
          }
        )
    )
  );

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

  # A runner of its own, since volumes and force_pull can't be set per label
  nixRunnerConfigYaml = lib.recursiveUpdate runnerConfigYaml {
    runner = {
      capacity = svcConfig.nix.capacity;
      labels = map (suffix: "nix${suffix}:docker://${nixImageRef}") suffixes;
    };
    container = {
      options = lib.concatStringsSep " " (
        foxDenLib.services.oci.options
        ++ [
          "--volume=/nix/store:/nix/store:ro"
          "--volume=${nixDaemonDir}:/nix/var/nix/daemon-socket:ro"
        ]
      );
      valid_volumes = [
        "/nix/store"
        nixDaemonDir
      ];
      # Loaded from the store (loadNixImage), no registry has it
      force_pull = false;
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
    nix = {
      enable = lib.mkEnableOption "the runner for the `nix` label, whose jobs use the host's Nix store";
      capacity = lib.mkOption {
        type = lib.types.ints.positive;
        default = svcConfig.capacity;
        defaultText = "capacity";
        description = "The capacity of concurrent jobs the `nix` runner can handle.";
      };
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
      (lib.mkIf svcConfig.nix.enable (
        lib.mkMerge [
          (services.make {
            name = "forgejo-runner-nix";
            inherit svcConfig pkgs config;
          }).config
          {
            sops.secrets."forgejo-runner-registration-nix" = {
              owner = "forgejo-runner";
              group = "forgejo-runner";
              mode = "0400";
            };

            # The image only links to these
            system.extraDependencies = nixImage.contents;

            systemd.services.forgejo-runner-nix = {
              confinement.packages = packages;
              path = packages;

              after = [
                "podman-forgejo-runner.service"
                "forgejo-runner-nix-daemon.socket"
              ];
              requires = [
                "podman-forgejo-runner.service"
                "forgejo-runner-nix-daemon.socket"
              ];
              # Restarting podman (as restarting the other runner does) kills the jobs
              partOf = [ "podman-forgejo-runner.service" ];

              serviceConfig = {
                ExecStart = "${pkgs.forgejo-runner}/bin/forgejo-runner daemon --config /config.yml";
                ExecReload = "${pkgs.coreutils}/bin/kill -s HUP $MAINPID";
                ExecStartPre = [
                  "${pkgs.coreutils}/bin/install -m 600 /registration.json /var/lib/forgejo-runner/nix/.runner"
                  loadNixImage
                ];
                Environment = [
                  "DOCKER_HOST=unix:///var/lib/forgejo-runner/podman.sock"
                  # Not the other runner's caches
                  "HOME=/var/lib/forgejo-runner/nix"
                ];
                BindReadOnlyPaths = containersEtcBinds ++ [
                  "/usr/bin/env"
                  "${pkgs.writers.writeYAML "config.yml" nixRunnerConfigYaml}:/config.yml"
                  "${config.sops.secrets."forgejo-runner-registration-nix".path}:/registration.json"
                ];
                PrivateTmp = true;
                User = "forgejo-runner";
                Group = "forgejo-runner";
                WorkingDirectory = "/var/lib/forgejo-runner/nix";
                StateDirectory = [
                  "forgejo-runner"
                  "forgejo-runner/nix"
                ];
                Nice = 5;
                TimeoutStopSec = "15s";
              };

              wantedBy = [ "multi-user.target" ];
            };

            # Mounted from here into the job containers
            systemd.services.podman-forgejo-runner.serviceConfig.BindReadOnlyPaths = [
              "/nix/store"
              nixDaemonDir
            ];
            # The image is as old as 1970 to podman, so pruned whenever no job uses it
            systemd.services.podman-forgejo-runner-prune.serviceConfig.ExecStartPost = loadNixImage;

            # A directory of its own that outlives the socket unit, so that the
            # mounts of it always show the current socket
            systemd.tmpfiles.rules = [
              "d ${nixDaemonDir} 0750 root forgejo-runner"
            ];

            # A second daemon on the host's store: downloads by fixed-output
            # derivations have the network of the daemon that builds them, so
            # through the host's own daemon a PR could get out of the runners' VLAN.
            systemd.sockets.forgejo-runner-nix-daemon = {
              description = "Nix daemon socket for Forgejo jobs";
              wantedBy = [ "sockets.target" ];
              socketConfig = {
                ListenStream = "${nixDaemonDir}/socket";
                # The daemon ignores sockets by any other name
                FileDescriptorName = "nix-daemon.socket";
                SocketUser = "root";
                SocketGroup = "forgejo-runner";
                SocketMode = "0660";
              };
            };
            systemd.services.forgejo-runner-nix-daemon = {
              description = "Nix daemon for Forgejo jobs";
              requires = [
                "forgejo-runner-nix-daemon.socket"
                containerHost.unit
              ];
              bindsTo = [ containerHost.unit ];
              after = [
                "forgejo-runner-nix-daemon.socket"
                containerHost.unit
              ];
              path = [
                config.nix.package
                config.programs.ssh.package
              ];
              environment = {
                NIX_CONF_DIR = nixDaemonConfig;
                CURL_CA_BUNDLE = config.security.pki.caBundle;
              };
              unitConfig.RequiresMountsFor = [
                "/nix/store"
                "/nix/var/nix/db"
              ];
              serviceConfig = {
                ExecStart = "${config.nix.package}/bin/nix-daemon --daemon";
                # A deploy restarting it lets running builds finish
                KillMode = "process";
                NetworkNamespacePath = containerHost.namespacePath;
                BindReadOnlyPaths = [ "${containerHost.resolvConf}:/etc/resolv.conf" ];
                # Would resolve names with the host's network
                InaccessiblePaths = [ "-/run/nscd" ];
                CPUSchedulingPolicy = config.nix.daemonCPUSchedPolicy;
                IOSchedulingClass = config.nix.daemonIOSchedClass;
                IOSchedulingPriority = config.nix.daemonIOSchedPriority;
                LimitNOFILE = 1048576;
                TasksMax = 1048576;
              };
            };
          }
        ]
      ))
    ]
  );
}
