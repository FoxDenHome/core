# The disk layouts our hosts share, for foxDen.install (modules/nixos/install.nix)
{ ... }:
let
  esp = mount: uuid: {
    size = if uuid == null then "16G" else "512M";
    content = {
      type = "esp";
      inherit mount uuid;
    };
  };
in
{
  # ESP, and LUKS with the LVM volume group "main" (swap and /nix) on the rest
  workstation =
    {
      serial,
      espUUID,
      luksUUID,
      swap ? "128G",
    }:
    {
      disks.main = {
        inherit serial;
        partitions = [
          (esp "/boot" espUUID)
          {
            content = {
              type = "luks";
              name = "primary";
              uuid = luksUUID;
              content = {
                type = "lvm";
                name = "main";
                volumes = [
                  {
                    name = "swap";
                    size = swap;
                    content.type = "swap";
                  }
                  {
                    name = "nix";
                    content = {
                      type = "xfs";
                      mount = "/nix";
                    };
                  }
                ];
              };
            };
          }
        ];
      };
    };

  # Two disks with an ESP each, and the rest of both a RAID1 (md0) with LUKS and /nix
  server =
    {
      serials,
      raidUUID,
    }:
    {
      disks =
        let
          disk = mount: serial: {
            inherit serial;
            partitions = [
              (esp mount null)
              {
                content = {
                  type = "raid";
                  name = "md0";
                };
              }
            ];
          };
        in
        {
          root0 = disk "/boot" (builtins.elemAt serials 0);
          root1 = disk "/boot2" (builtins.elemAt serials 1);
        };
      raids.md0 = {
        uuid = raidUUID;
        content = {
          type = "luks";
          name = "nixroot";
          content = {
            type = "xfs";
            mount = "/nix";
          };
        };
      };
    };
}
