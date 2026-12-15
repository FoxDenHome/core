{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.doridian-website;

  # fox.run's multiplayer relay (foxrun/), behind the site's nginx at /relay/
  relayListen = "127.0.0.1:8090";
  # Pages on the site's own names may connect to it
  siteHosts = lib.lists.uniqueStrings (
    lib.flatten (
      map (iface: iface.dns.fqdns) (
        lib.attrsets.attrValues (foxDenLib.hosts.getByName config svcConfig.host).interfaces
      )
    )
  );
in
{
  options.foxDen.services.doridian-website = services.http.mkOptions {
    name = "Doridian's website";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "doridian-website";
        target = ''
          root /web;
          index index.htm index.html;
        '';
        extraConfig =
          { proxyConfig, ... }:
          ''
            location /relay/ {
              ${proxyConfig}
              proxy_read_timeout 120s;
              proxy_pass http://${relayListen};
            }
          '';
      }).config
      (services.make {
        inherit svcConfig pkgs config;
        name = "foxrun-relay";
      }).config
      {
        systemd.services.doridian-website = {
          serviceConfig = {
            BindReadOnlyPaths = [
              "${pkgs.doridian-website}:/web"
            ];
          };
        };

        systemd.services.foxrun-relay = {
          serviceConfig = {
            ExecStart = "${lib.getExe pkgs.foxrun-relay} -listen ${relayListen} -origins ${lib.concatStringsSep "," siteHosts}";
            DynamicUser = true;
            Type = "simple";
          };
          wantedBy = [ "multi-user.target" ];
        };
      }
    ]
  );
}
