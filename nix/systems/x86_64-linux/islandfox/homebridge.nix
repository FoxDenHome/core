{ config, ... }:
let
  mkVlanHost = config.lib.foxDenSys.mkVlanHost;
in
{
  foxDen.services = config.lib.foxDen.sops.mkIfAvailable {
    homebridge = {
      enable = true;
      host = "homebridge";
    };
  };

  foxDen.hosts.hosts = {
    # iot, beside the home hubs (Apple TVs, HomePods) and the HomeKit devices
    # it sits next to. Its openings to the NVR and lan are in
    # landevices/iot-firewall.nix
    homebridge = mkVlanHost 3 {
      dns = {
        fqdns = [ "homebridge.foxden.network" ];
      };
      addresses = [
        "10.3.12.4/16"
        "fd2c:f4cb:63be:3::c04/64"
      ];
    };
  };
}
