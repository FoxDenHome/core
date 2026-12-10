# NetworkManager profiles. ensureProfiles writes them to /run, so profiles added
# by hand (GUI/nmcli) still go to the persisted /etc/NetworkManager/system-connections.
{ ... }:
{
  # Force the ConnectX-6 Dx port to 10GbE in udev, as the device appears and before
  # anything brings it up. Done by NetworkManager instead, the ethtool call came after
  # the link had already come up on autoneg (cold boots; mlx5 firmware keeps it over
  # warm reboots) and retrained it for ~4s mid-DHCP, so IPv4 often took a minute.
  # Matching here replaces 99-default.link, so carry its naming policy along.
  systemd.network.links."10-25gbe" = {
    matchConfig.PermanentMACAddress = "08:c0:eb:62:43:18";
    linkConfig = {
      NamePolicy = "keep kernel database onboard slot path";
      AlternativeNamesPolicy = "database onboard slot path mac";
      MACAddressPolicy = "persistent";
      BitsPerSecond = "10G";
      Duplex = "full";
      AutoNegotiation = false;
    };
  };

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
    };
    ipv4.method = "auto";
    ipv6 = {
      method = "auto";
      addr-gen-mode = "stable-privacy";
    };
  };
}
