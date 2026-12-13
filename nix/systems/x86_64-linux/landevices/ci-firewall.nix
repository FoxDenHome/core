{ lib, ... }:
let
  # The Forgejo runners' job containers (forgejo-runner-container on
  # bengalfox and islandfox), as in modules/nixos/deploy/push.nix
  runnerSubnets = [
    "10.6.11.0/24"
    "fd2c:f4cb:63be:6::b00/120"
  ];

  # What .forgejo/workflows/apply.yml reaches beyond the runners' VLAN: the
  # foxMail DKIM keys (dns/dns.py). Also the binary cache, which
  # .forgejo/workflows/nix-cache.yml polls.
  targets = [
    {
      name = "icefox";
      addresses = [
        "10.99.2.2"
        "fd2c:f4cb:63be::a63:202"
      ];
      ports = [ 9002 ];
    }
    # islandfox/nix-cache.nix
    {
      name = "nix-cache";
      comment = "ci-nix-cache";
      addresses = [
        "10.2.11.48"
        "fd2c:f4cb:63be:2::b30"
      ];
      ports = [ 80 ];
    }
    # The deploy jobs of FoxDen/ntpi and FoxDen/crossfox SSH in as abflash
    # to flash the image they just built
    {
      name = "ntpi";
      comment = "ci-deploy-ntpi";
      addresses = [
        "10.1.0.123"
        "10.2.0.123"
        "fd2c:f4cb:63be:1::7b"
        "fd2c:f4cb:63be:2::7b"
      ];
      ports = [ 22 ];
    }
    # The deploy job of FoxDen/tinytime pushes firmware over HTTP (tools/ota.py).
    # tinytime has ntpi's addresses.
    {
      name = "tinytime";
      comment = "ci-deploy-tinytime";
      addresses = [
        "10.1.0.123"
        "10.2.0.123"
        "fd2c:f4cb:63be:1::7b"
        "fd2c:f4cb:63be:2::7b"
      ];
      ports = [ 80 ];
    }
    {
      name = "crossfox";
      comment = "ci-deploy-crossfox";
      addresses = [
        "10.5.10.3"
        "fd2c:f4cb:63be:5::a03"
      ];
      ports = [ 22 ];
    }
  ];
in
{
  # Rules mixing IPv4 and IPv6 are dropped by foxDenLib.global.firewall
  foxDen.firewall.rules = lib.flatten (
    map (
      target:
      map (
        source:
        map (
          destination:
          map (port: {
            table = "filter";
            chain = "forward";
            action = "accept";
            protocol = "tcp";
            dstport = port;
            comment = target.comment or "ci-apply-${target.name}";
            inherit source destination;
          }) target.ports
        ) target.addresses
      ) runnerSubnets
    ) targets
  );
}
