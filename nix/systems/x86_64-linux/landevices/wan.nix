{ ... }:
let
  # The only dynamic records: each router keeps its own name pointed at its
  # WAN address, and the primary keeps wan. Everything else that is reachable
  # from outside is an ALIAS to wan (see mkIfaceDynDns in foxDenLib.hosts).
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
      value = "10.2.1.1";
      horizon = "internal";
    }
    {
      fqdn = "vpn.foxden.network";
      type = "AAAA";
      ttl = 3600;
      value = "fd2c:f4cb:63be:2::101";
      horizon = "internal";
    }
    {
      fqdn = "ext-router.foxden.network";
      type = "CNAME";
      ttl = 3600;
      value = "router.foxden.network.";
      horizon = "external";
    }
    {
      fqdn = "ext-router-backup.foxden.network";
      type = "CNAME";
      ttl = 3600;
      value = "router-backup.foxden.network.";
      horizon = "external";
    }
    {
      fqdn = "ext-router.foxden.network";
      type = "A";
      ttl = 3600;
      value = "10.2.6.1";
      horizon = "internal";
    }
    {
      fqdn = "ext-router-backup.foxden.network";
      type = "A";
      ttl = 3600;
      value = "10.2.6.2";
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
  ++ map mkWanRec [
    "wan"
    "router"
    "router-backup"
  ];
}
