# Desktop: ASUS ROG STRIX X870E-E, Ryzen 9000X3D, RX 7900 XTX, ConnectX-6 Dx
{ config, lib, ... }:
{
  imports = [ ../../../profiles/workstation ];

  # foxden-install turns this off by itself for a first boot before the secrets can be read
  foxDen.sops.available = true;

  system.stateVersion = "26.11";

  # restic via the backupmgr secret (config.json); /home is under /nix/persist
  foxDen.services.backupmgr.enable = config.lib.foxDen.sops.mkIfAvailable true;

  # HomeAssistant can shut it down (the VPN daemon's shutdownd feature)
  foxDen.vpn.shutdownd = true;

  boot.initrd.luks.devices.primary.device = "/dev/disk/by-uuid/109b3c9d-376a-478b-95f0-aa2c1e77c673";

  fileSystems."/boot" = {
    device = "/dev/disk/by-uuid/A088-F197";
    fsType = "vfat";
    options = [
      "fmask=0022"
      "dmask=0022"
      "nofail"
    ];
  };

  boot.kernelParams = [ "nvme_core.default_ps_max_latency_us=5500" ];
  boot.kernelModules = [
    "sg"
    "thunderbolt-net"
    "uleds"
  ];

  boot.kernel.sysctl."vm.min_free_kbytes" = lib.mkForce 262144;

  hardware.amdgpu = {
    initrd.enable = true;
    opencl.enable = true;
    overdrive = {
      enable = true;
      ppfeaturemask = "0xfff7ffff";
    };
  };
  services.lact.enable = true;
  environment.persistence."/nix/persist/system".directories = [ "/etc/lact" ];

  services.udev.extraRules = ''
    # Prefer the 3D V-Cache CCD
    ACTION=="add", DRIVER=="amd_x3d_vcache", RUN+="/bin/sh -c 'echo cache > %S/%p/amd_x3d_mode'"
  '';
}
