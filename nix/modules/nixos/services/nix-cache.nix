{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.nix-cache;
  clientConfig = config.foxDen.nixCache;
  host = foxDenLib.hosts.getByName config svcConfig.host;

  gcRootsDir = "/nix/var/nix/gcroots/nix-cache";
  harmoniaBind = "127.0.0.1:5000";

  harmoniaConfig = (pkgs.formats.toml { }).generate "harmonia.toml" {
    bind = harmoniaBind;
    workers = 4;
    max_connection_rate = 256;
    priority = 30; # Ahead of cache.nixos.org (40)
  };

  # Builds every host's toplevel at the newest commit of the flake, so the
  # store (and with it harmonia) holds their closures. Loops until the
  # commit it built is still the newest one, since a start while it runs is
  # a no-op and would otherwise miss a commit.
  buildScript = ''
    set -uo pipefail

    built=""
    failed=0
    while true; do
      rev="$(nix flake metadata --refresh --json ${lib.escapeShellArg svcConfig.flake} | jq -r .locked.rev)"
      if [ -z "$rev" ] || [ "$rev" = null ]; then
        echo "Could not resolve the flake's revision" >&2
        exit 1
      fi
      if [ "$rev" = "$built" ]; then
        break
      fi

      echo "Building revision $rev"
      failed=0
      for target in ${lib.escapeShellArgs svcConfig.targets}; do
        echo "Building $target"
        if ! nix build --keep-going --out-link "${gcRootsDir}/$target" \
          ${lib.escapeShellArg svcConfig.flake}"&rev=$rev#nixosConfigurations.$target.config.system.build.toplevel"; then
          echo "Building $target failed" >&2
          failed=1
        fi
      done
      built="$rev"
    done
    exit "$failed"
  '';
in
{
  options.foxDen.nixCache = with lib.types; {
    enable = lib.mkOption {
      type = bool;
      default = true;
      description = "Use the FoxDen binary cache as a substituter.";
    };
    url = lib.mkOption {
      type = str;
      default = "http://nix-cache.foxden.network";
    };
    publicKey = lib.mkOption {
      type = str;
      default = "nix-cache.foxden.network-1:d9rS/tOXkE+v/mwq14ZgtGJ/SI4G5Nl51aM3OpeDHFI=";
    };
  };

  options.foxDen.services.nix-cache =
    with lib.types;
    services.http.mkOptions {
      name = "Nix binary cache";
    }
    // {
      flake = lib.mkOption {
        type = str;
        default = "git+https://git.foxden.network/FoxDen/core?dir=nix";
        description = "Flake to build the hosts from. Must contain a query string, since the revision is appended with &rev=.";
      };
      targets = lib.mkOption {
        type = listOf str;
        default = [ ];
        description = "nixosConfigurations whose toplevel gets built into the cache.";
      };
    };

  config = lib.mkMerge [
    (lib.mkIf clientConfig.enable {
      nix.settings = {
        substituters = [ clientConfig.url ];
        trusted-public-keys = [ clientConfig.publicKey ];
        # Roaming hosts can't always reach the cache, so give up on it quickly
        # and build locally instead of failing.
        connect-timeout = 5;
        fallback = true;
      };
    })
    (lib.mkIf svcConfig.enable (
      lib.mkMerge [
        (services.http.make {
          inherit svcConfig pkgs config;
          name = "http-nix-cache";
          target = "proxy_pass http://${harmoniaBind};";
        }).config
        (services.make {
          inherit svcConfig pkgs config;
          name = "nix-cache";
        }).config
        {
          # Serves its own store, no point in asking itself
          foxDen.nixCache.enable = false;

          sops.secrets.nix-cache-sign-key = config.lib.foxDen.sops.mkIfAvailable { };

          nix.settings.allowed-users = [
            "nix-cache"
            "nix-cache-build"
          ];

          # Not services.harmonia: the Forgejo runner may already use that on
          # the same machine.
          # Not in sockets.target: the netns is an ordinary service (after
          # basic.target), and that ordering cycle makes systemd drop one of
          # them at boot.
          systemd.sockets.nix-cache = {
            wantedBy = [ "multi-user.target" ];
            unitConfig.DefaultDependencies = false;
            requires = [
              "sysinit.target"
              host.unit
            ];
            bindsTo = [ host.unit ];
            after = [
              "sysinit.target"
              host.unit
            ];
            before = [ "shutdown.target" ];
            conflicts = [ "shutdown.target" ];
            socketConfig = {
              ListenStream = harmoniaBind;
              NetworkNamespacePath = host.namespacePath;
            };
          };

          systemd.services.nix-cache = {
            requires = [ "nix-cache.socket" ];
            after = [ "nix-cache.socket" ];

            environment = {
              CONFIG_FILE = harmoniaConfig;
              SIGN_KEY_PATHS = "%d/sign-key";
              HOME = "/run/nix-cache";
            };

            serviceConfig = {
              ExecStart = lib.getExe pkgs.harmonia;
              User = "nix-cache";
              Group = "nix-cache";
              DynamicUser = true;
              Type = "notify";
              WatchdogSec = 15;
              Restart = "on-failure";
              UMask = "0066";
              RuntimeDirectory = "nix-cache";
              LoadCredential = lib.mkIf config.foxDen.sops.available [
                "sign-key:${config.sops.secrets.nix-cache-sign-key.path}"
              ];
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
              NoNewPrivileges = true;
              LimitNOFILE = 65536;
              Nice = 5;
            };
          };

          users.users.nix-cache-build = {
            isSystemUser = true;
            group = "nix-cache-build";
            description = "Nix binary cache builder";
          };
          users.groups.nix-cache-build = { };

          systemd.tmpfiles.rules = [
            "d ${gcRootsDir} 0755 nix-cache-build nix-cache-build"
          ];

          systemd.services.nix-cache-build = {
            description = "Build all hosts into the Nix binary cache";
            after = [ "network-online.target" ];
            wants = [ "network-online.target" ];
            # A deploy restarting it would throw away a long build; the loop
            # picks up new commits anyway.
            restartIfChanged = false;

            path = [
              config.nix.package
              pkgs.git
              pkgs.jq
            ];
            script = buildScript;
            serviceConfig = {
              Type = "oneshot";
              User = "nix-cache-build";
              Group = "nix-cache-build";
              CacheDirectory = "nix-cache-build";
              Environment = [ "HOME=%C/nix-cache-build" ];
              Nice = 10;
            };
          };

          systemd.timers.nix-cache-build = {
            wantedBy = [ "timers.target" ];
            timerConfig = {
              OnCalendar = "daily";
              RandomizedDelaySec = "1h";
              Persistent = true;
            };
          };

          # Deploys run nixos-update, so build the cache right after each one
          systemd.services.nixos-update = {
            onSuccess = [ "nix-cache-build.service" ];
            onFailure = [ "nix-cache-build.service" ];
          };
        }
      ]
    ))
  ];
}
