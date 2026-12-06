{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.kiwix;

  defaultDataDir = "/var/lib/kiwix";
  ifDefaultData = lib.mkIf (svcConfig.dataDir == defaultDataDir);

  # library.xml (rebuilt from the ZIMs present by `kiwix-update reindex`, which
  # kiwix-serve reloads by itself) and the updater's status file
  runDir = "/run/kiwix";

  updateEnv = {
    KIWIX_DATA_DIR = svcConfig.dataDir;
    KIWIX_LIBRARY = "${runDir}/library.xml";
    KIWIX_UPDATE_STATUS = "${runDir}/update-status.json";
    KIWIX_MANAGE = "${pkgs.kiwix-tools}/bin/kiwix-manage";
  };

  # `kiwix-update status|check` for admins, with this host's paths
  kiwixUpdateCli = pkgs.writeShellScriptBin "kiwix-update" ''
    ${lib.concatStringsSep "\n" (
      lib.mapAttrsToList (k: v: "export ${k}=${lib.escapeShellArg v}") updateEnv
    )}
    exec ${pkgs.kiwix-update}/bin/kiwix-update "$@"
  '';
in
{
  options.foxDen.services.kiwix = {
    dataDir = lib.mkOption {
      type = lib.types.path;
      default = defaultDataDir;
      description = "Directory to store kiwix data";
    };
    autoUpdate = {
      enable = lib.mkEnableOption "updating the ZIMs in dataDir to their newest build in the Kiwix catalog (`kiwix-update status` shows progress)";
      onCalendar = lib.mkOption {
        type = lib.types.str;
        default = "weekly";
        description = "When to look for newer ZIMs (systemd OnCalendar)";
      };
    };
  }
  // (services.http.mkOptions {
    name = "Kiwix server";
  });

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.make {
        name = "kiwix";
        inherit svcConfig pkgs config;
      }).config
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "http-kiwix";
        target = "proxy_pass http://127.0.0.1:8080;";
      }).config
      {
        users.users.kiwix = {
          isSystemUser = true;
          description = "kiwix service user";
          group = "kiwix";
        };
        users.groups.kiwix = { };

        environment.systemPackages = [ kiwixUpdateCli ];

        systemd.tmpfiles.rules = [
          "d ${runDir} 0755 kiwix kiwix -"
        ];

        systemd.services.kiwix = {
          confinement.packages = [
            pkgs.kiwix-tools
            pkgs.kiwix-update
          ];
          environment = updateEnv;

          serviceConfig = {
            BindPaths = [
              svcConfig.dataDir
              runDir
            ];

            User = "kiwix";
            Group = "kiwix";

            ExecStartPre = [
              "${pkgs.kiwix-update}/bin/kiwix-update reindex"
            ];
            ExecStart = [
              "${pkgs.kiwix-tools}/bin/kiwix-serve --address=127.0.0.1 --port=8080 --monitorLibrary --library ${updateEnv.KIWIX_LIBRARY}"
            ];
            WorkingDirectory = svcConfig.dataDir;

            StateDirectory = ifDefaultData "kiwix";
          };

          wantedBy = [ "multi-user.target" ];
        };

        # Picks up ZIMs changed by anything but kiwix-update (syncoid, by hand)
        systemd.services.kiwix-reindex = {
          after = [ "kiwix.service" ];
          environment = updateEnv;
          serviceConfig = {
            Type = "oneshot";
            User = "kiwix";
            Group = "kiwix";
            ExecStart = "${pkgs.kiwix-update}/bin/kiwix-update reindex";
            ProtectSystem = "strict";
            ProtectHome = true;
            PrivateTmp = true;
            PrivateNetwork = true;
            NoNewPrivileges = true;
            ReadWritePaths = [ runDir ];
          };
        };
        systemd.timers.kiwix-reindex = {
          wantedBy = [ "timers.target" ];
          timerConfig = {
            OnBootSec = "10m";
            OnUnitActiveSec = "10m";
          };
        };

        environment.persistence."/nix/persist/kiwix" = ifDefaultData {
          hideMounts = true;
          directories = [
            {
              directory = defaultDataDir;
              user = "kiwix";
              group = "kiwix";
              mode = "u=rwx,g=,o=";
            }
          ];
        };
      }
      (lib.mkIf svcConfig.autoUpdate.enable (
        lib.mkMerge [
          # In kiwix's netns, so it goes out the same way kiwix-serve does
          (services.make {
            name = "kiwix-update";
            inherit svcConfig pkgs config;
          }).config
          {
            # kiwix-update replaces the ZIMs as kiwix
            systemd.tmpfiles.rules = [
              "z ${svcConfig.dataDir} 0755 kiwix kiwix -"
            ];

            systemd.services.kiwix-update = {
              confinement.packages = [
                pkgs.kiwix-tools
                pkgs.kiwix-update
              ];
              environment = updateEnv;
              after = [ "network-online.target" ];
              wants = [ "network-online.target" ];

              serviceConfig = {
                Type = "oneshot";
                Restart = "no";
                TimeoutStartSec = "infinity";
                User = "kiwix";
                Group = "kiwix";
                BindPaths = [
                  svcConfig.dataDir
                  runDir
                ];
                Nice = 10;
                IOSchedulingClass = "idle";
                ExecStart = "${pkgs.kiwix-update}/bin/kiwix-update update";
              };
            };

            systemd.timers.kiwix-update = {
              wantedBy = [ "timers.target" ];
              timerConfig = {
                OnCalendar = svcConfig.autoUpdate.onCalendar;
                RandomizedDelaySec = "6h";
                Persistent = true;
              };
            };
          }
        ]
      ))
    ]
  );
}
