{ config, ... }:
let
  mkVlanHost = config.lib.foxDenSys.mkVlanHost;
in
{
  foxDen.services = config.lib.foxDen.sops.mkIfAvailable {
    foxcompute = {
      enable = true;
      host = "foxcompute";
      tls.enable = true;
      oAuth = {
        enable = true;
        clientId = "foxcompute";
        displayName = "foxcompute";
      };
    };
    foxcompute-agent = {
      description = "Home server for the services people notice most (login, Home Assistant, LLM on the iGPU). Fast cores, but keep it small.";
      tags = [ "server" ];
      priority = 0.5;
      reserve = {
        threads = 6;
        memoryGB = 64;
      };
    };
  };

  foxDen.hosts.hosts = {
    foxcompute = mkVlanHost 2 {
      dns = {
        fqdns = [ "compute.foxden.network" ];
        dynDns = true;
      };
      # Public, for laptops away from home and rented servers
      webservice.enable = true;
      email.allowedFrom = [ "foxcompute@foxden.network" ];
      addresses = [
        "10.2.11.51/16"
        "fd2c:f4cb:63be:2::b33/64"
      ];
    };
  };
}
