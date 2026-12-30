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
  # /etc/containers entries are symlinks into /etc/static, which confinement hides,
  # so bind each one from its store path. Follows the nixpkgs layout (*.conf.d etc.).
  containersEtcBinds = lib.mapAttrsToList (_: entry: "${entry.source}:/etc/${entry.target}") (
    lib.filterAttrs (
      name: entry: entry.enable && lib.hasPrefix "containers/" name
    ) config.environment.etc
  );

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

  # The job containers mount the host's store and build through a Nix daemon of
  # their own (below)
  nixImage = pkgs.forgejo-runner-image;
  nixImageRef = "${nixImage.imageName}:${nixImage.imageTag}";
  nixDaemonDir = "/run/forgejo-runner-nix-daemon";

  loadNixImage = "${pkgs.podman}/bin/podman --url unix:///var/lib/forgejo-runner/podman.sock load --quiet --input ${nixImage}";

  # /etc/nix/nix.conf's settings, except who may use it, and without
  # nix-cache's ccache directory, which jobs could poison, and the hook that
  # skips tests (skip-tests.nix)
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
              "pre-build-hook"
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
      labels = map (suffix: "nix${suffix}:docker://${nixImageRef}") suffixes;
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
      options = lib.concatStringsSep " " (
        foxDenLib.services.oci.options
        ++ [
          "--volume=/nix/store:/nix/store:ro"
          "--volume=${nixDaemonDir}:/nix/var/nix/daemon-socket:ro"
        ]
      );
      network = "";
      enable_ipv6 = true;
      privileged = true;
      workdir_parent = "";
      valid_volumes = [
        "/nix/store"
        nixDaemonDir
      ];
      docker_host = "-";
      # Loaded from the store (loadNixImage), no registry has it
      force_pull = false;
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
      description = "Suffixes of the extra `nix-<suffix>` labels, besides `nix`.";
    };
  }
  // services.mkOptions {
    name = "Forgejo runner server";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.make {
        name = "forgejo-runner-nix";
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

        sops.secrets."forgejo-runner-registration-nix" = {
          owner = "forgejo-runner";
          group = "forgejo-runner";
          mode = "0400";
        };

        # The image only links to these
        system.extraDependencies = nixImage.contents;

        # Deploys don't stop running jobs
        foxDen.deferredRestarts.forgejo-runner = {
          units = [
            "forgejo-runner-nix"
            "podman-forgejo-runner"
          ];
          restart = "forgejo-runner-nix";
          # Every job runs in a container
          busy = ''
            [ -n "$(${pkgs.podman}/bin/podman --url unix:///var/lib/forgejo-runner/podman.sock ps --quiet)" ]
          '';
          # It finishes jobs it just took, which have no container yet (shutdown_timeout)
          drain = true;
        };

        systemd.services.forgejo-runner-nix = {
          confinement.packages = packages;
          path = packages;

          after = [
            "podman-forgejo-runner.service"
            "forgejo-runner-nix-daemon.socket"
          ];
          requires = [
            "podman-forgejo-runner.service"
          ];
          # Not required, so restarting the socket doesn't stop the runner
          wants = [ "forgejo-runner-nix-daemon.socket" ];

          serviceConfig = {
            ExecStart = "${pkgs.forgejo-runner}/bin/forgejo-runner daemon --config /config.yml";
            ExecReload = "${pkgs.coreutils}/bin/kill -s HUP $MAINPID";
            ExecStartPre = [
              "${pkgs.coreutils}/bin/install -m 600 /registration.json /var/lib/forgejo-runner/nix/.runner"
              loadNixImage
            ];
            Environment = [
              "DOCKER_HOST=unix:///var/lib/forgejo-runner/podman.sock"
              "HOME=/var/lib/forgejo-runner/nix"
            ];
            BindReadOnlyPaths = containersEtcBinds ++ [
              "/usr/bin/env"
              "${pkgs.writers.writeYAML "config.yml" runnerConfigYaml}:/config.yml"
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

        systemd.services.podman-forgejo-runner-prune = lib.mkMerge [
          podmanServiceBase
          {
            # Until its restart, the runner uses the old image, which this would delete
            unitConfig.ConditionPathExists = "!${config.foxDen.deferredRestarts.forgejo-runner.pendingFile}";
            serviceConfig = {
              Type = "oneshot";
              ExecStart = "${pkgs.podman}/bin/podman system prune --all --force --volumes --filter until=${toString (7 * 24)}h";
              # The image is as old as 1970 to podman, so pruned whenever no job uses it
              ExecStartPost = loadNixImage;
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

        systemd.services.podman-forgejo-runner = lib.mkMerge [
          podmanServiceBase
          {
            serviceConfig = {
              Type = "exec";
              # Mounted from here into the job containers
              BindReadOnlyPaths = [
                "/nix/store"
                nixDaemonDir
              ];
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
            partOf = [ "forgejo-runner-nix.service" ];

            wantedBy = [ "multi-user.target" ];
          }
        ];

        # nixDaemonDir is a directory of its own that outlives the socket unit, so
        # that the mounts of it always show the current socket
        systemd.tmpfiles.rules = [
          "d /run/user-podman-forgejo-runner 0700 forgejo-runner forgejo-runner"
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
          # Otherwise a deploy stops its socket, too, instead of just restarting it
          stopIfChanged = false;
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
