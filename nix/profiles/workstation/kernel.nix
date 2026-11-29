{
  lib,
  config,
  systemArch,
  nix-cachyos-kernel,
  ...
}:
let
  cfg = config.foxDen.workstation.kernel;

  # Same as linux-cachyos-dori: the "cachyos" scheduler (BORE), tuned for zen4.
  # Taken from the input's own nixpkgs so it matches cache.lantian.pub.
  cachyPackages = nix-cachyos-kernel.legacyPackages.${systemArch}.linuxPackages-cachyos-bore-zen4;
in
{
  options.foxDen.workstation.kernel.patches = lib.mkOption {
    type = lib.types.listOf lib.types.path;
    default = [ ];
    description = ''
      Extra patches for the CachyOS kernel. Any patch means building the kernel
      locally, since the binary cache only has the stock one.
    '';
  };

  config = {
    boot.kernelPackages =
      if cfg.patches == [ ] then
        cachyPackages
      else
        cachyPackages.extend (
          final: prev: {
            kernel = prev.kernel.override { inherit (cfg) patches; };
          }
        );

    nix.settings = {
      substituters = [ "https://cache.lantian.pub/lantian" ];
      trusted-public-keys = [ "lantian:WVGO7vsRMSEN+h7Lp7kv6SAmrkEXgUGbbXm7jMDjBuQ=" ];
    };

    # Built into linux-cachyos-dori as an extra module
    hardware.cpu.amd.ryzen-smu.enable = true;

    boot.kernelModules = [ "ntsync" ];
  };
}
