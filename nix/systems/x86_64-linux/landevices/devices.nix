{ ... }:
{
  # tinyden's web UI logs in with Kanidm (src/web.c): a public client with
  # PKCE, whose preferred_username is the SFTP user name
  config.foxDen.services.kanidm.oauth2.tinyden = {
    present = true;
    public = true;
    displayName = "tinyden";
    preferShortUsername = true;
    originUrl = "https://tinyden.foxden.network/oauth/callback";
    originLanding = "https://tinyden.foxden.network/";
    imageFile = ../../../files/icons/nas.svg;
    scopeMaps.login-users = [
      "openid"
      "profile"
    ];
  };

  config.foxDen.hosts.hosts = {
    # tinyden/ (ESP32-P4 file vault). tinyden.yml's deploy job pushes firmware to it.
    tinyden = {
      ssh = true; # SFTP only
      interfaces.default = {
        driver.name = "null";
        dns.fqdns = [ "tinyden.foxden.network" ];
        mac = "e8:f6:0a:e8:9f:d8";
        addresses = [
          "10.5.10.3/16"
          "fd2c:f4cb:63be:5::a03/64"
        ];
      };
      # Its own HTTPS (certificate from devicecerts on islandfox), on the LAN
      # only: never webservice.enable, which would publish it through foxIngress
      launcher.webUI.url = "https://tinyden.foxden.network/";
    };
    remarkable.interfaces.default = {
      driver.name = "null";
      dns.fqdns = [ "remarkable.foxden.network" ];
      mac = "c0:84:7d:20:57:c0";
      addresses = [ "10.2.10.5/16" ];
    };
    ups-dori-office = {
      interfaces.default = {
        driver.name = "null";
        dns.fqdns = [ "ups-dori-office.foxden.network" ];
        mac = "00:0C:15:03:74:03";
        addresses = [ "10.1.11.3/16" ];
      };
      launcher.webUI = {
        url = "https://ups-dori-office.foxden.network/";
        radius = true;
      };
    };
  };
}
