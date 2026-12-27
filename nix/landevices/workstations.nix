{ ... }:
{
  config.foxDen.hosts.hosts =
    let
      mkIntf = (
        intf: {
          interfaces.default = {
            driver.name = "null";
          }
          // intf;
        }
      );
    in
    {
      capefox = {
        ssh = true;
      }
      // (mkIntf {
        dns = {
          fqdns = [ "capefox.foxden.network" ];
        };
        mac = "7c:e7:12:81:29:9b";
        addresses = [
          "10.2.10.3/16"
        ];
      });
      capefox-wired = {
        ssh = true;
      }
      // (mkIntf {
        dns = {
          fqdns = [ "capefox-wired.foxden.network" ];
        };
        mac = "00:30:93:12:12:38";
        addresses = [
          "10.2.10.4/16"
        ];
      });
      fennec = {
        ssh = true;
      }
      // (mkIntf {
        dns = {
          fqdns = [ "fennec.foxden.network" ];
        };
        mac = "08:C0:EB:62:43:18";
        addresses = [
          "10.2.10.1/16"
        ];
      });
      # The Mac (systems/aarch64-darwin/silverfox). The MAC is that of its USB network
      # adapter: another adapter needs its own here
      silverfox = {
        ssh = true;
      }
      // (mkIntf {
        dns = {
          fqdns = [ "silverfox.foxden.network" ];
        };
        mac = "6c:6e:07:1b:1d:24";
        addresses = [
          "10.2.10.7/16"
        ];
      });
      wizzy-desktop = mkIntf {
        dns = {
          fqdns = [ "wizzy-desktop.foxden.network" ];
        };
        mac = "08:C0:EB:BF:37:0E";
        addresses = [
          "10.2.10.2/16"
        ];
      };
    };
}
