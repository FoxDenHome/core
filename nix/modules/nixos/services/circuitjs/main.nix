{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  # CircuitJS's "Create short URL" (packages/circuitjs-shortener), behind nginx at /shorturl
  shortenerListen = "127.0.0.1:8090";

  svcConfig = config.foxDen.services.circuitjs;
in
{
  options.foxDen.services.circuitjs = (
    services.http.mkOptions {
      name = "CircuitJS";
    }
  );

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "circuitjs";
        target = "root /web;";
        extraConfig =
          { securityHeaderConfig, proxyConfig, ... }:
          ''
            location ~ \.cache\. {
              ${securityHeaderConfig}
              add_header Cache-Control "public, max-age=31536000, immutable" always;
              root /web;
            }

            location = / {
              return 307 $scheme://$http_host/circuitjs.html;
            }

            location = /shorturl {
              ${proxyConfig}
              proxy_pass http://${shortenerListen};
            }
          '';
      }).config
      (services.make {
        inherit svcConfig pkgs config;
        name = "circuitjs-shortener";
      }).config
      {
        sops.secrets.foxcaves-shortener = config.lib.foxDen.sops.mkIfAvailable {
          inherit (config.sops.secrets."github-token-env") sopsFile;
        };

        systemd.services.circuitjs = {
          serviceConfig = {
            BindReadOnlyPaths = [
              "${pkgs.circuitjs}/share/circuitjs:/web"
            ];
          };
        };

        systemd.services.circuitjs-shortener = {
          serviceConfig = {
            ExecStart = "${lib.getExe pkgs.circuitjs-shortener} -listen ${shortenerListen}";
            EnvironmentFile = config.lib.foxDen.sops.mkIfAvailable config.sops.secrets.foxcaves-shortener.path;
            DynamicUser = true;
            Type = "simple";
          };
          wantedBy = [ "multi-user.target" ];
        };
      }
    ]
  );
}
