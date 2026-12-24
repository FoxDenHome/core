{ config, ... }:
let
  mkV6Host = config.lib.foxDenSys.mkV6Host;
in
{
  # SuperBrick in the browser, and its accounts (/account). A closed alpha:
  # an account takes an invite, which `superbrick-invite` prints (as root)
  foxDen.services.superbrick-hub = {
    enable = true;
    host = "bricks";
    registration = false;
    cdn = "https://cdn.foxden.network";
    issues = "https://git.foxden.network/FoxDen/SuperBrick-reports";
    # On bengalfox
    ownServers = [
      "bricks1.doridian.net:4433"
      "redzone.doridian.net:4434"
    ];
    tls = {
      enable = true;
      hsts = "preload";
    };
  };

  foxDen.hosts.hosts = {
    bricks = mkV6Host {
      dns = {
        fqdns = [
          "bricks.doridian.net"
        ];
      };
      webservice.enable = true;
      addresses = [
        "2607:5300:60:7065::1:e/112"
        "10.99.12.14/24"
        "fd2c:f4cb:63be::a63:c0e/120"
      ];
    };
  };
}
