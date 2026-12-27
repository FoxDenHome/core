# Lists the Mac at compute.foxden.network (modules/nixos/services/foxcompute.nix). Only
# listed: foxcompute-logins needs systemd, so there are no claims on Macs.
{
  config,
  lib,
  pkgs,
  hostName,
  ...
}:
let
  # The hub's package also has the agent for every other platform
  agent = pkgs.foxcompute.overrideAttrs {
    outputs = [ "out" ];
    subPackages = [ "cmd/foxcompute-agent" ];
    postInstall = "";
  };
  token = config.sops.secrets."foxcompute-agent-token".path;
  meta = pkgs.writers.writeJSON "foxcompute-agent.json" {
    ssh = "${hostName}.foxden.network";
  };
in
{
  config = lib.mkIf config.foxDen.sops.available {
    sops.secrets."foxcompute-agent-token" = {
      sopsFile = ../../secrets/foxcompute-agent.yaml;
      owner = "nobody";
    };

    launchd.daemons.foxcompute-agent = {
      script = ''
        /bin/wait4path ${token}
        exec ${agent}/bin/foxcompute-agent -hub https://compute.foxden.network \
          -hostname ${hostName} -token-file ${token} -meta ${meta} -disks /nix,/
      '';
      serviceConfig = {
        UserName = "nobody";
        RunAtLoad = true;
        KeepAlive = true;
        Nice = 5;
        StandardErrorPath = "/var/log/foxcompute-agent.log";
      };
    };
  };
}
