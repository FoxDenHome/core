{ ... }:
let
  # The only dynamic record: the UniFi gateway's DDNS keeps wan pointed at its
  # WAN address (set up by hand on the console, with the DynamicURL from
  # `dns/dns.py dynamic-keys`). Everything else that is reachable from outside
  # is an ALIAS to wan (see mkIfaceDynDns in foxDenLib.hosts).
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
    {
      fqdn = "vpn.foxden.network";
      type = "CNAME";
      ttl = 3600;
      value = "wan.foxden.network.";
      horizon = "external";
    }
    {
      fqdn = "vpn.foxden.network";
      type = "A";
      ttl = 3600;
      value = "10.2.0.1";
      horizon = "internal";
    }
    {
      fqdn = "vpn.foxden.network";
      type = "AAAA";
      ttl = 3600;
      value = "fd2c:f4cb:63be:2::1";
      horizon = "internal";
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
