{ ... }:
let
  # The only dynamic record: the UniFi gateway's DDNS keeps wan pointed at its
  # WAN address (set up by hand on the console, with the DynamicURL from
  # `dns/dns.py dynamic-keys`). Everything else that is reachable from outside
  # is a CNAME to wan (see mkIfaceDynDns in foxDenLib.hosts).
  mkWanRec = suffix: {
    fqdn = "${suffix}.foxden.network";
    type = "A";
    value = "127.0.0.1";
    ttl = 300;
    dynDns = true;
    horizon = "external";
  };
in
{
  config.foxDen.dns.records = [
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
  ]
  ++ [ (mkWanRec "wan") ];
}
