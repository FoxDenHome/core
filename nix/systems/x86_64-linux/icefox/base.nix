{ config, ... }:
{
  # foxden-install turns this off by itself for a first boot before the secrets can be read
  foxDen.sops.available = true;
  foxDen.boot.secure = true;
  foxDen.boot.espMounts = [ "/boot2" ];

  system.stateVersion = "26.05";

  imports = [ ../../../profiles/server.nix ];
  systemd.services."serial-getty@ttyS1".enable = true;
  boot.kernelParams = [
    "console=tty1"
    "console=ttyS1,115200n8"
    # iTLB multihit mitigation splits guest huge pages, and the only guest
    # (arcticfox) is trusted
    "kvm.nx_huge_pages=off"
  ];
  hardware.enableRedistributableFirmware = true;
  hardware.cpu.intel.updateMicrocode = true;
  boot.initrd.kernelModules = [ ];
  boot.kernelModules = [
    "kvm-intel"
    "i40e"
  ];
  boot.extraModulePackages = [ ];
  powerManagement.cpuFreqGovernor = "performance";

  services.timesyncd.servers = [
    "ntp0.ovh.net"
  ];

  boot.swraid = {
    enable = true;
    mdadmConf = ''
      MAILFROM icefox@foxden.network
      MAILADDR alerts@doridian.net
      ARRAY /dev/md0 metadata=1.2 UUID=cd1e1189:475d9079:85633b66:6b8bb9f8
    '';
  };

  boot.initrd.luks.devices = {
    nixroot = {
      device = "/dev/md0";
      allowDiscards = true;
    };
  };

  fileSystems."/" = {
    device = "none";
    fsType = "tmpfs";
    options = [ "mode=755" ];
  };

  fileSystems."/nix" = {
    device = "/dev/mapper/nixroot";
    fsType = "xfs";
  };

  fileSystems."/boot" = {
    device = "/dev/disk/by-id/ata-INTEL_SSDSC2BB480G7_BTDV718408J2480BGN-part1";
    fsType = "vfat";
    options = [
      "fmask=0022"
      "dmask=0022"
      "nofail"
    ];
  };

  fileSystems."/boot2" = {
    device = "/dev/disk/by-id/ata-INTEL_SSDSC2BB480G7_PHDV732601C1480BGN-part1";
    fsType = "vfat";
    options = [
      "fmask=0022"
      "dmask=0022"
      "nofail"
    ];
  };

  foxDen.nixCache.enable = false;
  foxDen.services = {
    watchdog.enable = true;
    backupmgr.enable = config.lib.foxDen.sops.mkIfAvailable true;
  };
}
