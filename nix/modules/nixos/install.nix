# What foxden-install (installer/) sets this host up with from nothing, or repairs: its disks and
# what's on them. The running system doesn't use any of it, but it's checked against the parts of
# the config that mount these disks. Each host has it in its disks.nix.
{
  config,
  lib,
  extendModules,
  ...
}:
let
  cfg = config.foxDen.install;

  contentType = lib.types.submodule {
    options = with lib.types; {
      type = lib.mkOption {
        type = enum [
          "esp"
          "raid"
          "luks"
          "lvm"
          "xfs"
          "swap"
          "zfs"
        ];
      };
      name = lib.mkOption {
        type = nullOr str;
        default = null;
        description = "Of the RAID or pool this is a member of, the LUKS mapping, or the volume group.";
      };
      uuid = lib.mkOption {
        type = nullOr str;
        default = null;
        description = "UUID (LUKS) or volume ID (ESP) that the config finds it by.";
      };
      mount = lib.mkOption {
        type = nullOr str;
        default = null;
      };
      content = lib.mkOption {
        type = nullOr contentType;
        default = null;
        description = "What's in the LUKS container.";
      };
      volumes = lib.mkOption {
        type = listOf partType;
        default = [ ];
        description = "Logical volumes, in the order they get created.";
      };
    };
  };

  partType = lib.types.submodule {
    options = with lib.types; {
      name = lib.mkOption {
        type = nullOr str;
        default = null;
      };
      size = lib.mkOption {
        type = nullOr (strMatching "[0-9]+[MGT]");
        default = null;
        description = "null for the rest of the space.";
      };
      content = lib.mkOption { type = contentType; };
    };
  };

  # Every content, with those inside of it
  flatten =
    c:
    [ c ]
    ++ lib.concatMap (v: flatten v.content) c.volumes
    ++ lib.optionals (c.content != null) (flatten c.content);
  contents =
    lib.concatMap (d: lib.concatMap (p: flatten p.content) d.partitions) (lib.attrValues cfg.disks)
    ++ lib.concatMap (r: flatten r.content) (lib.attrValues cfg.raids);
  ofType = type: lib.filter (c: c.type == type) contents;

  realMounts = lib.filterAttrs (
    _: fs:
    lib.elem fs.fsType [
      "vfat"
      "xfs"
    ]
  ) config.fileSystems;
  zfsDatasets = lib.unique (
    map (fs: fs.device) (lib.filter (fs: fs.fsType == "zfs") (lib.attrValues config.fileSystems))
  );
  poolOf = dataset: lib.head (lib.splitString "/" dataset);
  luksDevices = config.boot.initrd.luks.devices;
in
{
  options.foxDen.install = with lib.types; {
    disks = lib.mkOption {
      default = { };
      description = "This host's disks. A disk that isn't its own (a pool's data disks) has no partitions.";
      type = attrsOf (submodule {
        options = {
          serial = lib.mkOption {
            type = str;
            description = "As lsblk shows it.";
          };
          partitions = lib.mkOption {
            type = listOf partType;
            default = [ ];
          };
        };
      });
    };
    raids = lib.mkOption {
      default = { };
      description = "mdadm RAID1s of the partitions with content.type raid and this name.";
      type = attrsOf (submodule {
        options = {
          uuid = lib.mkOption { type = str; };
          content = lib.mkOption { type = contentType; };
        };
      });
    };
    pools = lib.mkOption {
      default = { };
      description = "ZFS pools. Their datasets are those the config mounts.";
      type = attrsOf (submodule {
        options = {
          vdevs = lib.mkOption {
            type = listOf (submodule {
              options = {
                class = lib.mkOption {
                  type = nullOr (enum [ "special" ]);
                  default = null;
                };
                type = lib.mkOption { type = str; };
                members = lib.mkOption {
                  type = listOf str;
                  description = "Names of disks, or DISK:PARTITION.";
                };
              };
            });
          };
          options = lib.mkOption {
            type = attrsOf str;
            default = { };
          };
          properties = lib.mkOption {
            type = attrsOf str;
            default = { };
            description = "Of the pool's root dataset.";
          };
          root = lib.mkOption {
            type = str;
            description = "The encrypted dataset everything is in.";
          };
          rootProperties = lib.mkOption {
            type = attrsOf str;
            default = { };
          };
          keyFile = lib.mkOption {
            type = str;
            description = "File in nix/secrets with the raw key, which is also the name of its sops secret.";
          };
        };
      });
    };

    manifest = lib.mkOption {
      type = raw;
      readOnly = true;
      description = "All that foxden-install needs to know about this host.";
    };
    bringup = lib.mkOption {
      type = raw;
      readOnly = true;
      description = ''
        This system without its secrets, for a first boot before the new host key is in .sops.yaml.
        Root's password is the one foxden-install asked for.
      '';
    };
    bringupPasswordFile = lib.mkOption {
      type = str;
      readOnly = true;
      default = "/nix/persist/foxden/bringup/password-hash";
    };
  };

  config = {
    foxDen.install.manifest = {
      host = config.networking.hostName;
      hostId = config.networking.hostId;
      inherit (cfg) disks raids bringupPasswordFile;
      pools = lib.mapAttrs (
        name: pool:
        pool
        // {
          datasets = lib.sort (a: b: a < b) (lib.filter (d: poolOf d == name) zfsDatasets);
        }
      ) cfg.pools;
      datasetMounts = lib.listToAttrs (
        map (fs: lib.nameValuePair fs.device fs.mountPoint) (
          lib.filter (fs: fs.fsType == "zfs") (lib.attrValues config.fileSystems)
        )
      );
      # Whether there's something for --restore
      backups = config.foxDen.services.backupmgr.enable;
      secureBoot = config.foxDen.boot.secure;
      hostKeys = map (key: {
        inherit (key) path type;
        bits = key.bits or null;
      }) config.services.openssh.hostKeys;
      sopsFiles = lib.unique (
        map (secret: baseNameOf (toString secret.sopsFile)) (lib.attrValues config.sops.secrets)
      );
    };

    foxDen.install.bringup =
      let
        inherit (config.boot) kernelPatches;
      in
      (extendModules {
        modules = [
          (
            { config, lib, ... }:
            {
              foxDen.sops.available = lib.mkForce false;
              # The same kernel, even where a service that is off without its secrets patches it (ksmbd):
              # it's in the binary cache, or gets built once and not twice
              boot.kernelPatches = lib.mkForce kernelPatches;
              environment.etc."foxden/bringup".text = "";
              users.mutableUsers = false;
              users.users.root.hashedPasswordFile = cfg.bringupPasswordFile;
              users.users.doridian.hashedPasswordFile = lib.mkIf (
                !config.foxDen.services.kanidm.login
              ) cfg.bringupPasswordFile;
            }
          )
        ];
      }).config.system.build.toplevel;

    assertions = lib.optionals (cfg.disks != { }) (
      [
        {
          assertion =
            lib.sort (a: b: a < b) (map (c: c.mount) (ofType "esp" ++ ofType "xfs"))
            == lib.attrNames realMounts;
          message = "foxDen.install must have all of the disks' file systems: ${toString (lib.attrNames realMounts)}";
        }
        {
          assertion = lib.all (
            fs: fs.fsType == "xfs" || lib.elem fs.mountPoint config.foxDen.boot.espMounts
          ) (lib.attrValues realMounts);
          message = "Every ESP must be in foxDen.boot.espMounts";
        }
        {
          assertion = lib.sort (a: b: a < b) (map (c: c.name) (ofType "luks")) == lib.attrNames luksDevices;
          message = "foxDen.install must have all of boot.initrd.luks.devices";
        }
        {
          assertion = lib.all (p: cfg.pools ? ${p}) (map poolOf zfsDatasets);
          message = "foxDen.install must have all ZFS pools that are mounted";
        }
      ]
      ++ map (c: {
        assertion = c.uuid == null || luksDevices.${c.name}.device == "/dev/disk/by-uuid/${c.uuid}";
        message = "foxDen.install has another UUID for ${c.name} than boot.initrd.luks.devices";
      }) (ofType "luks")
      ++ map (c: {
        assertion = c.uuid == null || config.fileSystems.${c.mount}.device == "/dev/disk/by-uuid/${c.uuid}";
        message = "foxDen.install has another UUID for ${c.mount} than fileSystems";
      }) (ofType "esp")
      ++ lib.mapAttrsToList (name: raid: {
        assertion = lib.hasInfix "/dev/${name} metadata=1.2 UUID=${raid.uuid}" config.boot.swraid.mdadmConf;
        message = "foxDen.install has another UUID for ${name} than boot.swraid.mdadmConf";
      }) cfg.raids
    );
  };
}
