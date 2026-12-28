# NetworkManager profiles. ensureProfiles writes them to /run, so wifis added by
# hand (GUI/nmcli) still go to the persisted /etc/NetworkManager/system-connections.
{ config, ... }:
{
  # networkmanager-env holds FOXDEN_WIFI_PSK=...; envsubst fills it in below
  sops.secrets."networkmanager-env" = config.lib.foxDen.sops.mkIfAvailable { };

  networking.networkmanager.ensureProfiles = config.lib.foxDen.sops.mkIfAvailable {
    environmentFiles = [ config.sops.secrets."networkmanager-env".path ];
    profiles.FoxDen = {
      connection = {
        id = "FoxDen";
        uuid = "4d4d1ed2-39a7-479a-a791-ffb205a80999";
        type = "wifi";
        # No interface-name: it changes (wlp1s0, wlp4s0) when the GPU module is swapped for the
        # expansion bay module, which renumbers the PCI buses
      };
      wifi = {
        mode = "infrastructure";
        ssid = "FoxDen";
      };
      wifi-security = {
        key-mgmt = "sae";
        psk = "$FOXDEN_WIFI_PSK";
      };
      ipv4.method = "auto";
      ipv6.method = "auto";
    };
  };
}
