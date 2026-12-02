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

  package = pkgs.anisette-server-rs;
  port = 6969;

  dataDir = "/var/lib/anisette";
  stateDir = "${dataDir}/macos";

  # macOS 26.7.1 adid (x86_64), as pinned by anisette-server-rs
  # (assets/manifests/macos-26.json). Apple's binary can't go in the store, so
  # it's fetched on the host and checked against the pinned hash.
  adid = {
    path = "${dataDir}/CoreADI-26.x86_64";
    url = "https://sharebin.eu/files/CoreADI.x86_64";
    size = 3677696;
    sha256 = "4b6b320f08edcf5d65ed1141399b76a8d9323fee2045c577c5d2f30f35a5dae1";
  };

  # Every client can provision against it, so LAN and VPN only
  allowedNetworks = [
    "10.0.0.0/8"
    "fd2c:f4cb:63be::/48"
  ];

  setup = pkgs.writeShellScript "anisette-setup" ''
    set -euo pipefail
    export PATH=${
      lib.makeBinPath [
        pkgs.coreutils
        pkgs.curl
      ]
    }

    # Left over from the Windows ADI under Wine
    rm -rf ${dataDir}/wine ${dataDir}/icloud

    if ! echo '${adid.sha256}  ${adid.path}' | sha256sum --check --status 2>/dev/null; then
      tmp=$(mktemp ${dataDir}/.adid.XXXXXX)
      trap 'rm -f "$tmp"' EXIT
      # sharebin only hands the file out to a POST
      curl --disable --fail --silent --show-error --location \
        --proto '=https' --proto-redir '=https' \
        --connect-timeout 30 --max-time 120 --max-filesize ${toString adid.size} \
        --data "" --output "$tmp" '${adid.url}'
      echo '${adid.sha256}  '"$tmp" | sha256sum --check --status
      mv "$tmp" ${adid.path}
      trap - EXIT
    fi

    mkdir -p -m 0700 ${stateDir}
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
          serviceConfig = {
            ExecStartPre = [ setup ];
            ExecStart = [
              "${lib.getExe package} --backend macos --binary ${adid.path} --state-dir ${stateDir} --listen 127.0.0.1:${toString port}"
            ];

            DynamicUser = true;
            Type = "simple";
            # The first start provisions the server's own V1 identity with Apple
            TimeoutStartSec = "5min";
            Restart = "on-failure";
            RestartSec = "30s";

            WorkingDirectory = dataDir;
            StateDirectory = "anisette";
          };

          wantedBy = [ "multi-user.target" ];
        };
      }
    ]
  );
}
