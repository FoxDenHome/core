# What foxden-install sets up from nothing (modules/nixos/install.nix)
{ foxDenLib, lib, ... }:
let
  hdds = {
    hdd0 = "00017JMJ";
    hdd1 = "00017QC1";
    hdd2 = "0000020W";
    hdd3 = "00029NSS";
    hdd4 = "000089MN";
    hdd5 = "00018RLY";
    hdd6 = "0001REF5";
    hdd7 = "00001XTL";
  };

  # Half of the pool's special vdev, and of zssd
  ssd = serial: {
    inherit serial;
    partitions = [
      {
        size = "1T";
        content = {
          type = "zfs";
          name = "zhdd";
        };
      }
      {
        content = {
          type = "raid";
          name = "md1";
        };
      }
    ];
  };
in
{
  foxDen.install = lib.mkMerge [
    (foxDenLib.install.server {
      serials = [
        "S59CNZFNB03251F"
        "S4J4NG0M710513A"
      ];
      raidUUID = "d7b38210:439317d1:a74f0783:99635083";
    })
    {
      disks = lib.mapAttrs (_: serial: { inherit serial; }) hdds // {
        ssd0 = ssd "NZNCAH400864";
        ssd1 = ssd "NZNAAH602931";
      };
      raids.md1 = {
        uuid = "115c644c:fcb4a527:5d784e0c:9c379b03";
        content = {
          type = "luks";
          name = "zssd";
          content = {
            type = "xfs";
            mount = "/mnt/zssd";
          };
        };
      };
      pools.zhdd = {
        vdevs = [
          {
            type = "raidz2";
            members = lib.attrNames hdds;
          }
          {
            class = "special";
            type = "mirror";
            members = [
              "ssd0:1"
              "ssd1:1"
            ];
          }
        ];
        options.ashift = "13";
        properties = {
          mountpoint = "none";
          checksum = "blake3";
          devices = "off";
          setuid = "off";
        };
        root = "zhdd/ROOT";
        rootProperties = {
          recordsize = "1M";
          compression = "zstd";
          atime = "off";
          relatime = "on";
          sync = "disabled";
          special_small_blocks = "128K";
        };
        keyFile = "zfs-zhdd.key";
      };
    }
  ];
}
