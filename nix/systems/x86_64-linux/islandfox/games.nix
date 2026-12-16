{ config, ... }:
let
  mkVlanHost = config.lib.foxDenSys.mkVlanHost;
in
{
  foxDen.services = config.lib.foxDen.sops.mkIfAvailable {
    darksignsonline = {
      enable = true;
      domain = "darksignsonline.com";
      email = "noreply@darksignsonline.com";
      tls = {
        enable = true;
        hsts = "preload";
      };
      host = "darksignsonline";
    };
    factorio = {
      enable = false;
      host = "factorio";
    };
  };

  foxDen.hosts.hosts = {
    darksignsonline = mkVlanHost 2 {
      dns = {
        fqdns = [
          "darksignsonline.com"
          "www.darksignsonline.com"
        ];
        dynDns = true;
      };
      email.allowedFrom = [ "noreply@darksignsonline.com" ];
      webservice.enable = true;
      addresses = [
        "10.2.11.36/16"
        "fd2c:f4cb:63be:2::b24/64"
      ];
    };
    factorio = mkVlanHost 2 {
      dns = {
        fqdns = [
          "factorio.foxden.network"
        ];
        dynDns = true;
      };
      firewall.portForwards = [
        {
          protocol = "udp";
          port = 34197;
        }
      ];
      addresses = [
        "10.2.11.28/16"
        "fd2c:f4cb:63be:2::b1c/64"
      ];
    };
  };
}
