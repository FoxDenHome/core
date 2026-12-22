{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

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
          { securityHeaderConfig, ... }:
          ''
            location ~ \.cache\. {
              ${securityHeaderConfig}
              add_header Cache-Control "public, max-age=31536000, immutable" always;
              root /web;
            }

            location = / {
              return 307 $scheme://$http_host/circuitjs.html;
            }
          '';
      }).config
      {
        systemd.services.circuitjs = {
          serviceConfig = {
            BindReadOnlyPaths = [
              "${pkgs.circuitjs}/share/circuitjs:/web"
            ];
          };
        };
      }
    ]
  );
}
