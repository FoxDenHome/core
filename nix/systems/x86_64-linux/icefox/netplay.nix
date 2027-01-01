{ config, ... }:
let
  mkV6Host = config.lib.foxDenSys.mkV6Host;
in
{
  # Online play for the decomps' ports (netplay/): matchbox signaling at
  # wss://netplay.doridian.net/<game>, STUN at stun:netplay.doridian.net:3478,
  # and TerranDomain's own server at UDP 33335 and wss://netplay.doridian.net/terrandomain
  foxDen.services.netplay = {
    enable = true;
    host = "netplay";
    tls = {
      enable = true;
      hsts = "preload";
    };
  };

  foxDen.hosts.hosts = {
    netplay = mkV6Host {
      dns = {
        fqdns = [
          "netplay.doridian.net"
        ];
      };
      webservice.enable = true;
      # STUN and TerranDomain, on icefox's own IPv4 (IPv6 reaches the host directly)
      firewall.portForwards = [
        {
          protocol = "udp";
          port = 3478;
        }
        {
          protocol = "udp";
          port = 33335;
        }
      ];
      addresses = [
        "2607:5300:60:7065::1:d/112"
        "10.99.12.13/24"
        "fd2c:f4cb:63be::a63:c0d/120"
      ];
    };
  };
}
