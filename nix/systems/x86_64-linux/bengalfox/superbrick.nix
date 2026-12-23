{ config, ... }:
let
  mkVlanHost = config.lib.foxDenSys.mkVlanHost;
in
{
  # A SuperBrick world for those with an account at bricks.doridian.net. The
  # master server there (icefox) lists this one as its `ownServers` has it
  foxDen.services.superbrick-server = {
    enable = true;
    host = "bricks1";
    serverName = "Bricks 1";
    description = "The first world";
  };

  foxDen.hosts.hosts = {
    bricks1 = mkVlanHost 2 {
      dns = {
        fqdns = [ "bricks1.doridian.net" ];
        dynDns = true;
      };
      firewall.portForwards = [
        {
          protocol = "udp";
          port = config.foxDen.services.superbrick-server.port;
        }
      ];
      addresses = [
        "10.2.11.49/16"
        "fd2c:f4cb:63be:2::b31/64"
      ];
    };
  };
}
