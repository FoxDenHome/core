{ config, ... }:
let
  mkV6Host = config.lib.foxDenSys.mkV6Host;
in
{
  # Brickstead in the browser, and its accounts (/account). Anyone can make one;
  # without `registration` it takes an invite, which `brickstead-invite` prints
  # (as root)
  foxDen.services.brickstead-hub = {
    enable = true;
    host = "bricks";
    registration = true;
    cdn = "https://cdn.foxden.network";
    email = "brickstead@foxden.network";
    issues = "https://git.foxden.network/FoxDen/Brickstead-reports";
    # On bengalfox
    ownServers = [
      "bricks1.doridian.net:4433"
      "redzone.doridian.net:4434"
    ];
    officialServers = [
      # bricks1
      "948d9fb19dfa4584d4653583846424be99a3198661411db83b82e2507059ca75"
      # redzone
      "5391187a04c30742d0204689d5ed38ea24057e24e6c3564800164b21b7609232"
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
      email.allowedFrom = [ "brickstead@foxden.network" ];
      webservice.enable = true;
      addresses = [
        "2607:5300:60:7065::1:e/112"
        "10.99.12.14/24"
        "fd2c:f4cb:63be::a63:c0e/120"
      ];
    };
  };
}
