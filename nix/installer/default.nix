# Live installer as a single UKI: kernel, cmdline and an initrd that carries the
# whole Nix store (squashfs), so it boots from any ESP without looking for disk
# labels. .forgejo/workflows/pxe.yml builds and signs it and puts it on the
# router, which lan boots it from (../../pxe/). For a FAT USB stick, build and
# sign it with ../installer-uki.sh and copy it there as EFI/BOOT/BOOTX64.EFI.
{
  config,
  lib,
  pkgs,
  modulesPath,
  ...
}:
let
  homeCfg =
    { ... }:
    {
      home.stateVersion = config.system.nixos.release;
      home.file.".config/nixpkgs/config.nix" = {
        enable = true;
        force = true;
        text = "{ allowUnfree = true; }";
      };
    };
in
{
  imports = [
    "${modulesPath}/installer/netboot/netboot-minimal.nix"
  ];

  system.stateVersion = config.system.nixos.release;
  # netboot.nix tags the system "kexec"
  system.nixos.tags = lib.mkForce [ "installer" ];
  nixpkgs.config.allowUnfree = true;

  nix.settings = {
    experimental-features = [
      "configurable-impure-env"
      "nix-command"
      "flakes"
    ];
    # The hosts' own cache (modules/nixos/services/nix-cache.nix), if it's there: it has what
    # cache.nixos.org doesn't, like the workstations' kernel
    substituters = [ "http://nix-cache.foxden.network" ];
    trusted-public-keys = [
      "nix-cache.foxden.network-1:d9rS/tOXkE+v/mwq14ZgtGJ/SI4G5Nl51aM3OpeDHFI="
    ];
    connect-timeout = 5;
    fallback = true;
  };

  # Serial too, for the servers; the last console (screen) gets the login prompt
  boot.kernelParams = [
    "console=ttyS0,115200"
    "console=tty0"
  ];

  # Same ZFS as the hosts (modules/nixos/zfs.nix); base.nix already enables it
  boot.zfs.package = pkgs.zfs_2_4;
  boot.supportedFilesystems = [
    "vfat"
    "xfs"
    "ext4"
  ];

  # Don't assemble arrays when their disks show up (upstream's installer does): that already writes
  # to them. foxden-install does it itself; by hand, it's "mdadm --assemble --scan"
  boot.swraid.enable = lib.mkForce false;

  # Hosts and workstations: GPT + ESP, LUKS (TPM2 via systemd-cryptenroll), LVM
  # (VG "main"), XFS, ZFS on the servers, secure boot keys via sbctl
  environment.systemPackages = with pkgs; [
    (import ./foxden-install/package.nix { inherit pkgs; })
    age
    arch-install-scripts
    cryptsetup
    dosfstools
    efibootmgr
    git
    gptfdisk
    htop
    lvm2
    mdadm
    nano
    nvme-cli
    parted
    rsync
    sbctl
    sbsigntool
    screen
    smartmontools
    sops
    ssh-to-age
    tpm2-tools
    xfsprogs
  ];

  # The UKI carries the netboot ramdisk (initrd + squashfs Nix store) instead of
  # the plain initrd, so no root device has to be found
  boot.uki.settings.UKI.Initrd =
    "${config.system.build.netbootRamdisk}/${config.system.boot.loader.initrdFile}";

  # Upstream's (installer/netboot/netboot.nix), except that it doesn't pass
  # symlinks: callPackage then fills in the package pkgs.symlinks, which fails the
  # build. Drop this once nixpkgs builds without it.
  system.build.netbootRamdisk = lib.mkForce (
    pkgs.makeInitrdNG {
      inherit (config.boot.initrd) compressor compressorArgs;
      prepend = [ "${config.system.build.initialRamdisk}/initrd" ];
      symlinks = { };
      contents = [
        {
          source = config.system.build.squashfsStore;
          target = "/nix-store.squashfs";
        }
      ];
    }
  );

  # What pxe/deploy.sh signs and puts on the router (pxe/README.md): iPXE, which
  # the firmware gets over TFTP, and what it fetches over HTTP, far faster than the
  # firmware's TFTP would.
  system.build.pxe = pkgs.linkFarm "foxden-pxe" [
    {
      # snponly: uses the firmware's own network driver, on the NIC it booted from
      name = "ipxe.efi";
      path = "${
        pkgs.ipxe.override {
          embedScript = ../../pxe/embed.ipxe;
          enableDefaultPlatformTargets = false;
          additionalTargets."bin-x86_64-efi/snponly.efi" = null;
          firmwareBinary = "snponly.efi";
        }
      }/snponly.efi";
    }
    {
      name = "boot.ipxe";
      # Without Secure Boot the UKI takes its command line from iPXE instead of its
      # own, so it has to be given the same one
      path = pkgs.writeText "boot.ipxe" ''
        #!ipxe
        echo FoxDen installer (${config.system.nixos.label})
        # iPXE offers any other image it holds as an initrd, which the UKI brings itself
        imgfree
        chain --autofree installer.efi ${config.boot.uki.settings.UKI.Cmdline}
      '';
    }
    {
      name = "installer.efi";
      path = "${config.system.build.uki}/${config.system.boot.loader.ukiFile}";
    }
  ];

  home-manager = {
    useGlobalPkgs = true;
    users = {
      root = homeCfg;
      nixos = homeCfg;
    };
  };
}
