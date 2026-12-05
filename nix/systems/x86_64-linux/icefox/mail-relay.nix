{ lib, ... }:
let
  # Outbound SMTP of foxMail at home: the home WAN can't send on port 25, so
  # it connects through this SOCKS5 proxy over wg-s2s and leaves from icefox,
  # as icefox.foxden.network (which every zone's SPF allows). foxMail runs on
  # the UniFi console (landevices/udm-apps.nix).
  listenAddress = "10.99.2.2";
  listenPort = 1080;
  # foxMail's own address, and the gateway's wg-s2s addresses in case the
  # console masquerades into the tunnel
  routers = [
    "10.2.2.2/32"
    "10.99.0.1/32"
    "10.99.1.0/24"
  ];
  wgUnit = "wireguard-wg-foxden.service";
in
{
  services.dante = {
    enable = true;
    config = ''
      internal: ${listenAddress} port = ${toString listenPort}
      external: eno1np0
      external.rotation: route

      clientmethod: none
      socksmethod: none

      ${lib.concatMapStrings (from: ''
        client pass {
          from: ${from} to: 0/0
          log: error
        }
        socks pass {
          from: ${from} to: 0/0 port = 25
          command: connect
          protocol: tcp
          log: error
        }
      '') routers}
      client block {
        from: 0/0 to: 0/0
        log: connect error
      }

      socks block {
        from: 0/0 to: 0/0
        log: connect error
      }
    '';
  };

  # Binds the wg-foxden address, so wait for the tunnel and retry while it is missing
  systemd.services.dante = {
    after = [ wgUnit ];
    wants = [ wgUnit ];
    serviceConfig.RestartSec = "5s";
    startLimitIntervalSec = 0;
  };

  networking.firewall.interfaces.wg-foxden.allowedTCPPorts = [ listenPort ];
}
