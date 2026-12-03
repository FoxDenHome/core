{ config, ... }:
let
  mkVlanHost = config.lib.foxDenSys.mkVlanHost;
in
{
  # Local AI Key for UniFi Protect. On security, next to the NVR, so Protect
  # discovers it and reaches its ports (8080, 5432, UDP 10001) without routing
  foxDen.services.keystone = {
    enable = true;
    host = "keystone";
    # nvr.foxden.network (landevices/unifi-devices.nix)
    controllerAddress = "10.5.10.1";
    vision.baseUrl = "http://llm.foxden.network/v1";
    # Logs every AI Port RPC, to see what Protect sends when pairing a UniFi camera
    settings.log_level = "DEBUG";
  };

  foxDen.hosts.hosts = {
    keystone = mkVlanHost 5 {
      dns = {
        fqdns = [ "keystone.foxden.network" ];
      };
      addresses = [
        "10.5.10.4/16"
        "fd2c:f4cb:63be:5::a04/64"
      ];
    };
  };
}
