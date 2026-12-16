{ config, ... }:
let
  mkVlanHost = config.lib.foxDenSys.mkVlanHost;
  # Protect 7.4.118+ refuses an AI Key or AI Port whose MAC, with the
  # locally administered bit (0x02) cleared, is not in a Ubiquiti OUI. This
  # is Ubiquiti's 74:83:C2 with that bit set, so it can't clash with a real
  # Ubiquiti device
  mac = "76:83:c2:f5:99:af";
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
    # The AI Key reports the host's own MAC
    settings.device.mac = mac;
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
      inherit mac;
    };
  };
}
