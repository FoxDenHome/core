{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.netplay;

  # The signaling server, behind the service's nginx (wss://<host>/<game>/<room>)
  signalListen = "127.0.0.1:3536";
in
{
  options.foxDen.services.netplay = services.http.mkOptions {
    name = "Online play for the decomps' ports (netplay/)";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "netplay";
        target = ''
          proxy_read_timeout 120s;
          proxy_pass http://${signalListen};
        '';
      }).config
      (services.make {
        inherit svcConfig pkgs config;
        name = "foxden-netplay";
      }).config
      {
        systemd.services.foxden-netplay = {
          serviceConfig = {
            # STUN on UDP 3478, all addresses (a port forward brings IPv4 in)
            ExecStart = "${lib.getExe pkgs.foxden-netplay} -listen ${signalListen} -stun :3478";
            DynamicUser = true;
            Type = "simple";
            Restart = "always";
          };
          wantedBy = [ "multi-user.target" ];
        };
      }
    ]
  );
}
