{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;
  svcConfig = config.foxDen.services.anisette;

  package = pkgs.anisette-on-wine;
  port = 6969;

  dataDir = "/var/lib/anisette";
  # Wine prefix holding the provisioned CoreADI machine identity
  stateDir = "${dataDir}/wine";
  # iCloud for Windows libraries, fetched on the host (Apple's licence keeps them out of the store)
  icloudDir = "${dataDir}/icloud";

  # Every client shares the one provisioned machine identity, so LAN and VPN only
  allowedNetworks = [
    "10.0.0.0/8"
    "fd2c:f4cb:63be::/48"
  ];

  setup = pkgs.writeShellScript "anisette-setup" ''
    set -euo pipefail

    anisette-icloud-fetch ${icloudDir}

    if [ ! -f ${stateDir}/config.json ]; then
      anisette-on-wine init
    fi

    # Store paths change on upgrades, so always point the config at the current ones
    anisette-on-wine configure \
      --helper-path ${package.helper}/bin/anisette-helper.exe \
      --apple-support-dir 'Z:${lib.replaceStrings [ "/" ] [ "\\" ] icloudDir}' \
      --internet-services-dir 'Z:${lib.replaceStrings [ "/" ] [ "\\" ] icloudDir}'

    # Provisioning again would make Apple a new machine, so only do it once
    if [ ! -f ${stateDir}/provisioned ]; then
      anisette-on-wine provision
      touch ${stateDir}/provisioned
    fi

    # Don't leave the setup's wineserver and services.exe lingering in the unit
    WINEPREFIX=${stateDir}/prefix ${package.wine}/bin/wineserver -k || true
  '';
in
{
  options.foxDen.services.anisette = services.http.mkOptions {
    name = "Anisette";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "http-anisette";
        target = "proxy_pass http://127.0.0.1:${toString port};";
        extraConfig =
          { defaultTarget, ... }:
          let
            access = ''
              ${lib.concatMapStringsSep "\n" (net: "allow ${net};") allowedNetworks}
              deny all;
            '';
          in
          ''
            location = / {
              ${access}
              ${defaultTarget}
            }

            location /v3/ {
              ${access}
              ${defaultTarget}
            }
          '';
      }).config
      (services.make {
        inherit svcConfig pkgs config;
        name = "anisette";
      }).config
      {
        systemd.services.anisette = {
          path = [ package ];

          serviceConfig = {
            ExecStartPre = [ setup ];
            ExecStart = [
              "${lib.getExe package} serve --host 127.0.0.1 --port ${toString port}"
            ];

            DynamicUser = true;
            Type = "simple";
            # The first start downloads iCloud (~350 MB) and boots a Wine prefix
            TimeoutStartSec = "30min";

            Environment = [
              "ANISETTE_ON_WINE_HOME=${stateDir}"
              "HOME=${dataDir}"
              "PYTHONUNBUFFERED=1"
              "WINEDEBUG=-all"
            ];
            WorkingDirectory = dataDir;
            StateDirectory = "anisette";
          };

          wantedBy = [ "multi-user.target" ];
        };
      }
    ]
  );
}
