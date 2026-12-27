# Laptop: Framework Laptop 16 (Ryzen 7040)
{ lib, ... }:
{
  imports = [ ../../../profiles/workstation ];

  # foxden-install turns this off by itself for a first boot before the secrets can be read
  foxDen.sops.available = true;

  system.stateVersion = "26.11";

  boot.initrd.luks.devices.primary.device = "/dev/disk/by-uuid/36f40b57-b5bc-44cc-a6c4-af0cd33eecc8";

  fileSystems."/boot" = {
    device = "/dev/disk/by-uuid/C523-C015";
    fsType = "vfat";
    options = [
      "fmask=0022"
      "dmask=0022"
      "nofail"
    ];
  };

  boot.resumeDevice = "/dev/main/swap";
  boot.kernelParams = [
    # Hibernate despite lockdown (profiles/workstation/kernel.nix): swap is inside LUKS
    "lockdown_hibernate"
    "hibernate.compressor=lz4"
    # Carried over from the Arch install (amdgpu display core debug mask)
    "amdgpu.dcdebugmask=0x40000"
    # Never power down the RX 7700S module: waking it with an HDMI-CEC display on its USB-C port
    # deadlocks amdgpu (drm_dp_cec_attach inside rpm_resume). The iGPU has no runtime PM anyway.
    "amdgpu.runpm=0"
  ];

  boot.kernel.sysctl = {
    "vm.dirty_background_bytes" = lib.mkForce 268435456;
    "vm.dirty_bytes" = lib.mkForce 1073741824;
    "vm.min_free_kbytes" = lib.mkForce 131072;
    # Batch writeback so the SoC wakes up less often
    "vm.dirty_writeback_centisecs" = 1500;
    "vm.dirty_expire_centisecs" = 3000;
    "kernel.nmi_watchdog" = 0;
    "net.core.default_qdisc" = lib.mkForce "fq_codel";
    "net.ipv4.tcp_rmem" = lib.mkForce "4096 131072 16777216";
    "net.ipv4.tcp_wmem" = lib.mkForce "4096 16384 16777216";
    "net.core.netdev_max_backlog" = lib.mkForce 4096;
  };

  # Suspend (s2idle) and hibernate; systemd refuses them unless this is set
  foxDen.sleep.enable = true;

  hardware.amdgpu.initrd.enable = true;
  hardware.sensor.iio.enable = true;
}
