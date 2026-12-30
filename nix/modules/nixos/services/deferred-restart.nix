# Restarts services after a deploy only once they are idle: for the CI runners, whose jobs a
# restart would kill (the deploy's own one, too).
#
# A deploy leaves the units alone (restartIfChanged = false) and only notes in /run that one of
# them changed. That starts deferred-restart-<name>.service, which waits until nothing runs and
# then restarts them.
{
  config,
  lib,
  pkgs,
  ...
}:
let
  restarts = config.foxDen.deferredRestarts;

  pendingDir = "/run/foxden-deferred-restart";
in
{
  options.foxDen.deferredRestarts = lib.mkOption {
    default = { };
    description = "Services that a deploy doesn't restart itself, but only once they are idle.";
    type = lib.types.attrsOf (
      lib.types.submodule (
        { name, ... }:
        {
          options = {
            units = lib.mkOption {
              type = lib.types.listOf lib.types.str;
              description = "Services (without .service) whose changes need the restart.";
            };
            restart = lib.mkOption {
              type = lib.types.str;
              description = "Service to restart. The others have to follow it (partOf).";
            };
            busy = lib.mkOption {
              type = lib.types.lines;
              description = "Script that succeeds while the services must not be restarted.";
            };
            drain = lib.mkOption {
              type = lib.types.bool;
              default = false;
              description = ''
                Before the restart, send the service SIGTERM and wait for as long as it takes to
                exit, for services that then finish what they started since `busy` was checked.
              '';
            };
            pendingFile = lib.mkOption {
              type = lib.types.str;
              readOnly = true;
              default = "${pendingDir}/${name}";
              description = "Exists while a restart is due.";
            };
          };
        }
      )
    );
  };

  config = lib.mkIf (restarts != { }) {
    # /run/current-system is still the old system here. At boot there is none.
    system.activationScripts.deferredRestarts = lib.concatStrings (
      lib.mapAttrsToList (_: cfg: ''
        for unit in ${lib.escapeShellArgs (map (unit: "${unit}.service") cfg.units)}; do
          old="$(readlink -f "/run/current-system/etc/systemd/system/$unit" || :)"
          new="$(readlink -f "$systemConfig/etc/systemd/system/$unit" || :)"
          if [ -e "$old" ] && [ "$old" != "$new" ]; then
            mkdir -p ${pendingDir}
            touch ${cfg.pendingFile}
          fi
        done
      '') restarts
    );

    systemd.paths = lib.mapAttrs' (
      name: cfg:
      lib.nameValuePair "deferred-restart-${name}" {
        wantedBy = [ "multi-user.target" ];
        pathConfig.PathExists = cfg.pendingFile;
      }
    ) restarts;

    systemd.services =
      lib.mapAttrs' (
        name: cfg:
        lib.nameValuePair "deferred-restart-${name}" {
          description = "Restart ${cfg.restart} once it is idle";
          # The deploy that changes it may be one of the jobs it waits for
          restartIfChanged = false;
          path = [
            config.systemd.package
            pkgs.util-linux
          ];
          script = ''
            set -euo pipefail

            busy() {
              ${cfg.busy}
            }

            while true; do
              while busy; do
                sleep 15
              done
              # systemd only knows the new units once the switch is through
              exec 9>>/run/nixos/switch-to-configuration.lock
              if flock --nonblock 9; then
                break
              fi
              exec 9>&-
              sleep 15
            done
            flock --unlock 9
            exec 9>&-

            # First, so that a deploy from here on counts as a new change
            rm -f ${cfg.pendingFile}
            ${lib.optionalString cfg.drain ''
              pid="$(systemctl show --property=MainPID --value ${cfg.restart}.service)"
              if [ "$pid" != 0 ]; then
                echo "Waiting for ${cfg.restart} to finish"
                systemctl kill --kill-whom=main --signal=TERM ${cfg.restart}.service
                while [ "$(systemctl show --property=MainPID --value ${cfg.restart}.service)" = "$pid" ]; do
                  sleep 0.2
                done
              fi
            ''}
            systemctl restart ${cfg.restart}.service
          '';
          serviceConfig = {
            Type = "oneshot";
            TimeoutStartSec = "infinity";
          };
        }
      ) restarts
      // lib.genAttrs (lib.concatMap (cfg: cfg.units) (lib.attrValues restarts)) (_: {
        restartIfChanged = false;
      });
  };
}
