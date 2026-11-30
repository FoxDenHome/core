# Live installer as a single UKI: kernel, cmdline and an initrd that carries the
# whole Nix store (squashfs), so it boots from any ESP without looking for disk
# labels. Build and sign it with ../installer-uki.sh, then copy it to a FAT USB
# stick as EFI/BOOT/BOOTX64.EFI.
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
    substituters = [
      "https://cache.nixos-cuda.org"
      "https://cache.lantian.pub/lantian"
    ];
    trusted-public-keys = [
      "cache.nixos-cuda.org:74DUi4Ye579gUqzH4ziL9IyiJBlDpMRn9MBN8oNan9M="
      "lantian:WVGO7vsRMSEN+h7Lp7kv6SAmrkEXgUGbbXm7jMDjBuQ="
    ];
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

  # Hosts and workstations: GPT + ESP, LUKS (TPM2 via systemd-cryptenroll), LVM
  # (VG "main"), XFS, ZFS on the servers, secure boot keys via sbctl
  environment.systemPackages = with pkgs; [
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

  home-manager = {
    useGlobalPkgs = true;
    users = {
      root = homeCfg;
      nixos = homeCfg;
    };
  };
}
