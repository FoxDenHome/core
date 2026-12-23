{ ... }:
let
  # The dynamic records: the UniFi gateway's DDNS keeps them at its WAN
  # address (configured by `unifi/unifi.py apply --only ddns`, with the
  # DynamicURLs from `dns/dns.py dynamic-keys`). router is the console's own
  # name (internally its LAN address, router-local-ip.nix) and has its SSHFP.
  # Everything else that is reachable from outside is a CNAME to wan (see
  # mkIfaceDynDns in foxDenLib.hosts), never to router: an SSHFP lookup
  # follows the CNAME, so those names would get the console's host keys.
  mkWanRec = name: {
    fqdn = "${name}.foxden.network";
    type = "A";
    value = "127.0.0.1";
    ttl = 300;
    dynDns = true;
    horizon = "external";
  };
in
{
  config.foxDen.dns.records = [
    (mkWanRec "router")
    (mkWanRec "wan")
    # No internal records: the console's WireGuard servers only listen on its
    # WAN address (UniFi binds them to WANs, never a LAN), so the LAN reaches
    # them there too, through the public name.
    {
      fqdn = "vpn.foxden.network";
      type = "CNAME";
      ttl = 3600;
      value = "wan.foxden.network.";
      horizon = "external";
    }
    {
      fqdn = "ntp.foxden.network";
      type = "CNAME";
      ttl = 3600;
      value = "wan.foxden.network.";
      horizon = "external";
    }
  ];
}
