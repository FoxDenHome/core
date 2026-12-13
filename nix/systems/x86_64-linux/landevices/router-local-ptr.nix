{ lib, ... }:
let
  # tinytime is untagged on 1 and tagged on 2 (FoxDen/tinytime)
  vlans = [
    1
    2
  ];

  ipv4Root = "10.in-addr.arpa";
  ipv6Root = "e.b.3.6.b.c.4.f.c.2.d.f.ip6.arpa";
in
{
  config.foxDen.dns.records = lib.flatten (
    map (
      vlanInt:
      let
        vlan = toString vlanInt;
      in
      [
        {
          fqdn = "123.0.${vlan}.${ipv4Root}";
          type = "PTR";
          ttl = 3600;
          value = "tinytime.foxden.network.";
          horizon = "internal";
        }
        {
          fqdn = "b.7.0.0.0.0.0.0.0.0.0.0.0.0.0.0.${vlan}.0.0.0.${ipv6Root}";
          type = "PTR";
          ttl = 3600;
          value = "tinytime.foxden.network.";
          horizon = "internal";
        }
      ]
    ) vlans
  );
}
