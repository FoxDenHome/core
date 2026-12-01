# NetworkManager profiles. ensureProfiles writes them to /run, so profiles added
# by hand (GUI/nmcli) still go to the persisted /etc/NetworkManager/system-connections.
{ ... }:
{
  networking.networkmanager.ensureProfiles.profiles."25GbE" = {
    connection = {
      id = "25GbE";
      uuid = "d981502e-cd7e-388c-b678-af1d9501bf37";
      type = "ethernet";
      autoconnect-priority = -100;
    };
    ethernet = {
      mac-address = "08:C0:EB:62:43:18";
      mtu = 9000;
      speed = 10000;
      duplex = "full";
      auto-negotiate = false;
    };
    ipv4.method = "auto";
    ipv6 = {
      method = "auto";
      addr-gen-mode = "stable-privacy";
    };
  };
}
