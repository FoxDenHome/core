# What foxden-install sets up from nothing (modules/nixos/install.nix)
{ foxDenLib, lib, ... }:
{
  foxDen.install = lib.mkMerge [
    (foxDenLib.install.server {
      # base.nix also has them, in the ESPs' paths
      serials = [
        "BTDV718408J2480BGN"
        "PHDV732601C1480BGN"
      ];
      raidUUID = "cd1e1189:475d9079:85633b66:6b8bb9f8";
    })
    {
      disks.tank0.serial = "VRHWMKGK";
      disks.tank1.serial = "VRHW8D2K";
      pools.ztank = {
        vdevs = [
          {
            type = "mirror";
            members = [
              "tank0"
              "tank1"
            ];
          }
        ];
        options.ashift = "12";
        properties.mountpoint = "legacy";
        root = "ztank/ROOT";
        rootProperties.atime = "off";
        keyFile = "zfs-ztank.key";
      };
    }
  ];
}
