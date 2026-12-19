{ ... }:
{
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
