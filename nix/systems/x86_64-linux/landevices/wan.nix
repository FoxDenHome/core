{ ... }:
{
  config.foxDen.dns.records = [
    # The only dynamic record: the UniFi gateway's DDNS keeps router pointed at
    # its WAN address (configured by `unifi/unifi.py apply --only ddns`, with the
    # DynamicURL from `dns/dns.py dynamic-keys`). Everything else that is reachable from
    # outside is a CNAME to router (see mkIfaceDynDns in foxDenLib.hosts).
    # Internally router is the console's LAN address (router-local-ip.nix).
    {
      fqdn = "router.foxden.network";
      type = "A";
      value = "127.0.0.1";
      ttl = 300;
      dynDns = true;
      horizon = "external";
    }
    {
      fqdn = "wan.foxden.network";
      type = "CNAME";
      ttl = 3600;
      value = "router.foxden.network.";
      horizon = "external";
    }
    # No internal records: the console's WireGuard servers only listen on its
    # WAN address (UniFi binds them to WANs, never a LAN), so the LAN reaches
    # them there too, through the public name.
    {
      fqdn = "vpn.foxden.network";
      type = "CNAME";
      ttl = 3600;
      value = "router.foxden.network.";
      horizon = "external";
    }
    {
      fqdn = "ntp.foxden.network";
      type = "CNAME";
      ttl = 3600;
      value = "router.foxden.network.";
      horizon = "external";
    }
  ];
}
