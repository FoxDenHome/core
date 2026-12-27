{
  config,
  pkgs,
  hostName,
  lib,
  foxDenLib,
  ...
}:
{
  options.foxDen.deploy.push = with lib.types; {
    enable = lib.mkEnableOption "Enable push updates";
    interface = lib.mkOption {
      type = str;
      default = "default";
      description = "The interface on which the pusher is expected to reach this host.";
    };
  };

  config = lib.mkIf config.foxDen.deploy.push.enable {
    users.users.nixpush = {
      isNormalUser = true;
      autoSubUidGidRange = false;
      home = "/home/nixpush";
      shell = pkgs.fish;
      group = "nixpush";
      extraGroups = [
        "maintainers"
        "wheel"
      ];
      openssh.authorizedKeys.keys = [ foxDenLib.deploy.authorizedKey ];
    };
    users.groups.nixpush = { };

    foxDen.firewall.rules = map (subnet: {
      table = "filter";
      chain = "forward";
      action = "accept";
      source = subnet;
      gateway = "router";
      destination = {
        host = hostName;
        interface = config.foxDen.deploy.push.interface;
      };
      dstport = 22;
      protocol = "tcp";
      comment = "nixpush-allow-ssh";
    }) foxDenLib.deploy.pusherSubnets;
  };
}
