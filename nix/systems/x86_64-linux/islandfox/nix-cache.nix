{ config, ... }:
let
  mkVlanHost = config.lib.foxDenSys.mkVlanHost;
in
{
  foxDen.services = config.lib.foxDen.sops.mkIfAvailable {
    nix-cache = {
      enable = true;
      host = "nix-cache";
      # Workstations only; the servers build fast enough themselves and
      # still pick up whatever the cache happens to have.
      targets = [
        "capefox"
        "fennec"
      ];
    };
  };

  # Internal only (no webservice/dynDns): away from home, reach it over the VPN
  foxDen.hosts.hosts = {
    nix-cache = mkVlanHost 2 {
      dns = {
        fqdns = [ "nix-cache.foxden.network" ];
      };
      driver.name = "sriov";
      addresses = [
        "10.2.11.48/16"
        "fd2c:f4cb:63be:2::b30/64"
      ];
    };
  };
}
