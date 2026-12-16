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

  # Where the builder records how each revision went, served at /build-status/
  # for nix-cache.yml: <rev>/<target>.status (building, ok or failed) and
  # <rev>/<target>.log (the nix build output, then the full log of every
  # derivation whose builder failed).
  statusDir = "/var/lib/nix-cache-build/status";

  # Builds every host's toplevel at the newest commit of the flake, so the
  # store (and with it harmonia) holds their closures. Loops until the
  # commit it built is still the newest one, since a start while it runs is
  # a no-op and would otherwise miss a commit.
  buildScript = ''
    set -uo pipefail
    umask 022

    # Writes the file whole, so a reader never sees half of it
    put() {
      cat > "$1.tmp" && mv -f "$1.tmp" "$1"
    }

    # The derivations whose own builder failed (not those that only had a
    # failed dependency), from nix build's output
    failedDrvs() {
      sed 's/\x1b\[[0-9;]*[A-Za-z]//g' "$1" \
        | grep -A1 -E "Cannot build '/nix/store/[^']+\.drv'" \
        | grep -B1 'Reason: builder failed' \
        | sed -nE "s|.*Cannot build '(/nix/store/[^']+\.drv)'.*|\1|p"
      sed -nE "s|.*builder for '(/nix/store/[^']+\.drv)' failed.*|\1|p" "$1"
    }

    # Old revisions' status is of no use to anyone
    find ${statusDir} -mindepth 1 -maxdepth 1 -mtime +14 -exec rm -rf {} +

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
      revDir="${statusDir}/$rev"
      mkdir -p "$revDir"
      failed=0
      for target in ${lib.escapeShellArgs svcConfig.targets}; do
        echo "Building $target"
        log="$revDir/$target.log"
        echo building | put "$revDir/$target.status"
        if nix build --keep-going --out-link "${gcRootsDir}/$target" \
          ${lib.escapeShellArg svcConfig.flake}"&rev=$rev#nixosConfigurations.$target.config.system.build.toplevel" \
          2>&1 | tee "$log.tmp"; then
          mv -f "$log.tmp" "$log"
          echo ok | put "$revDir/$target.status"
        else
          echo "Building $target failed" >&2
          failed=1
          for drv in $(failedDrvs "$log.tmp" | sort -u); do
            printf '\n===== Log of %s (last 500 lines) =====\n' "$drv" >> "$log.tmp"
            nix log "$drv" 2>&1 | sed 's/\x1b\[[0-9;]*[A-Za-z]//g' | tail -n 500 >> "$log.tmp"
          done
          mv -f "$log.tmp" "$log"
          echo failed | put "$revDir/$target.status"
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
    ccacheDir = lib.mkOption {
      type = str;
      default = "/var/cache/ccache-nix";
      readOnly = true;
      description = ''
        ccache directory the nix-cache host exposes to its build sandboxes.
        Derivations built with ccache (the workstation kernel) use it when
        present and compile normally elsewhere. Part of their derivation, so
        it must not differ between hosts.
      '';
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
          extraConfig =
            { ... }:
            ''
              location /build-status/ {
                alias /build-status/;
                default_type text/plain;
                types { }
                charset utf-8;
              }
            '';
          target = "proxy_pass http://${harmoniaBind};";
        }).config
        (services.make {
          inherit svcConfig pkgs config;
          name = "harmonia";
        }).config
        (services.make {
          inherit svcConfig pkgs config;
          name = "nix-cache-build";
        }).config
        {
          # Serves its own store, no point in asking itself
          foxDen.nixCache.enable = false;

          sops.secrets.nix-cache-sign-key = config.lib.foxDen.sops.mkIfAvailable { };

          nix.settings.allowed-users = [
            "harmonia"
            "nix-cache-build"
          ];

          services.harmonia.cache = {
            enable = true;
            signKeyPaths = config.lib.foxDen.sops.mkIfAvailable [
              config.sops.secrets.nix-cache-sign-key.path
            ];
            settings = {
              bind = harmoniaBind;
              priority = 30; # Ahead of cache.nixos.org (40)
            };
          };

          # Not in sockets.target: the netns is an ordinary service (after
          # basic.target), and that ordering cycle makes systemd drop one of
          # them at boot.
          systemd.sockets.harmonia = {
            wantedBy = lib.mkForce [ "multi-user.target" ];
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
            socketConfig.NetworkNamespacePath = host.namespacePath;
          };

          systemd.services.harmonia = {
            serviceConfig = {
              BindReadOnlyPaths = [
                "/nix/store"
                "/nix/var/nix"
              ];
              Nice = 5;
              # Joins the host's netns via services.make instead
              PrivateNetwork = lib.mkForce false;
            };
          };

          # Compiler cache for the ccache-enabled derivations (the workstation
          # kernel), so a point release only recompiles the files it changed.
          # Every sandboxed build on this host can read and write it, so a
          # malicious derivation could poison it; acceptable since this host
          # only builds our own flake.
          environment.persistence."/nix/persist/system".directories = [
            {
              directory = clientConfig.ccacheDir;
              user = "root";
              group = "nixbld";
              mode = "u=rwx,g=rwx,o=";
            }
          ];
          nix.settings.extra-sandbox-paths = [ clientConfig.ccacheDir ];

          users.users.nix-cache-build = {
            isSystemUser = true;
            group = "nix-cache-build";
            description = "Nix binary cache builder";
          };
          users.groups.nix-cache-build = { };

          systemd.tmpfiles.rules = [
            "d ${gcRootsDir} 0755 nix-cache-build nix-cache-build"
            "d ${statusDir} 0755 nix-cache-build nix-cache-build"
          ];

          systemd.services.http-nix-cache.serviceConfig.BindReadOnlyPaths = [
            "${statusDir}:/build-status"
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
              StateDirectory = "nix-cache-build";
              Environment = [ "HOME=%C/nix-cache-build" ];
              Nice = 10;
              # Oneshot; the timer and the next deploy retry it
              Restart = "no";
              PrivateTmp = true;
              # Evaluates from the whole store and builds through the daemon
              BindReadOnlyPaths = [
                "/nix/store"
                "/nix/var/nix"
              ]
              ++ services.mkEtcPaths [ "nix" ];
              BindPaths = [ gcRootsDir ];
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
