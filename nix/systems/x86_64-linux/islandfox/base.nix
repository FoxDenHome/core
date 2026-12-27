{ config, lib, ... }:
{
  # foxden-install turns this off by itself for a first boot before the secrets can be read
  foxDen.sops.available = true;
  foxDen.boot.secure = true;
  foxDen.boot.espMounts = [ "/boot2" ];

  system.stateVersion = "26.05";

  imports = [ ../../../profiles/server.nix ];
  hardware.enableRedistributableFirmware = true;
  hardware.cpu.amd.updateMicrocode = true;
  boot.kernelModules = [
    # The MT7922's Bluetooth (USB, 0e8d:c616), for Home Assistant
    "btusb"
    "kvm-amd"
    "mlx5_core"
    "r8169"
    "rdma_cm"
  ];
  # The BIOS already tunnels the thunderbolt NIC. Resetting the USB4 host
  # router when the driver loads drops that tunnel in the middle of the mlx5
  # probe, which either wedges the NIC or sync-floods the data fabric (hard reset)
  boot.kernelParams = [ "thunderbolt.host_reset=0" ];
  foxDen.amdgpu.enable = true;
  services.hardware.bolt.enable = true;
  powerManagement.cpuFreqGovernor = "performance";

  # Compress idle anonymous memory in RAM. Swapping to zram is cheap, so let the
  # kernel use it instead of the swappiness of 0 that servers get in base.nix
  zramSwap = {
    enable = true;
    memoryPercent = 25;
  };
  boot.kernel.sysctl."vm.swappiness" = lib.mkForce 100;

  boot.swraid = {
    enable = true;
    mdadmConf = ''
      MAILFROM islandfox@foxden.network
      MAILADDR alerts@doridian.net
      ARRAY /dev/md0 metadata=1.2 UUID=44bb6487:5f9e160b:901236f6:191fb9b4
    '';
  };

  # The MT7922's Bluetooth (USB 0e8d:c616) is Home Assistant's; nothing here
  # uses its WiFi
  boot.extraModprobeConfig = ''
    blacklist mt7921e
  '';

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
    device = "/dev/nvme0n1p1";
    fsType = "vfat";
    options = [
      "fmask=0022"
      "dmask=0022"
      "nofail"
    ];
  };

  fileSystems."/boot2" = {
    device = "/dev/nvme1n1p1";
    fsType = "vfat";
    options = [
      "fmask=0022"
      "dmask=0022"
      "nofail"
    ];
  };

  foxDen.services = {
    watchdog.enable = true;
    ups.enable = true;
    backupmgr.enable = config.lib.foxDen.sops.mkIfAvailable true;
  };
}
