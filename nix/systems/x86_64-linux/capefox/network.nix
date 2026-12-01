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
        interface-name = "wlp1s0";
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
