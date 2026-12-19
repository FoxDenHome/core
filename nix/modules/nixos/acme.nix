{ config, lib, ... }:
{
  config = lib.mkMerge [
    {
      # DNS-01 goes through a public resolver, never the gateway: on the LAN
      # it answers names in our zones itself, and it caches the NXDOMAIN that
      # lego's CNAME lookup gets for the challenge (before its TXT exists) for
      # the zone's negative TTL of an hour. lego then only waits for the
      # authoritative servers (dnsRecursivePropagationCheck is off by
      # default). devicecerts' own lego runs use the same resolver.
      security.acme.defaults.dnsResolver = "8.8.8.8:53";
    }
    # Shared by everything that gets certificates through security.acme
    (lib.mkIf (config.security.acme.certs != { }) {
      environment.persistence."/nix/persist/foxden/services".directories = [
        {
          directory = "/var/lib/acme";
          user = "acme";
          group = "acme";
          mode = "u=rwx,g=rx,o=rx";
        }
      ];
    })
  ];
}
