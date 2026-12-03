{
  config,
  lib,
  systemArch,
  nix-cachyos-kernel,
  ...
}:
let
  # Same as linux-cachyos-dori: the "cachyos" scheduler (BORE), tuned for zen4.
  cachyPackages = nix-cachyos-kernel.legacyPackages.${systemArch}.linuxPackages-cachyos-bore-zen4;
in
{
  # One patched kernel for every workstation, so nix-cache builds it once.
  boot.kernelPackages = cachyPackages.extend (
    final: prev: {
      kernel = prev.kernel.override {
        patches = [
          # min_brightness = 1 for the Framework 16 NE160QDM-NZ6 panel (capefox), so the
          # lowest step isn't off. Matched by DMI + panel ID, so a no-op elsewhere.
          ../../files/kernel/framework16_backlight_quirk.patch
          # `lockdown_hibernate` param: allow hibernation under lockdown (only for swap
          # inside LUKS). Does nothing unless the param is set.
          ../../files/kernel/lockdown_hibernate.patch
        ];
        # Build-time decoder self-test (CachyOS defconfig turns it on). Its bzImage
        # step needs sources the -dev output drops, so rebuildImage below fails.
        structuredExtraConfig.X86_DECODER_SELFTEST = lib.kernel.no;
      };
    }
  );

  # Module signing for lockdown, with no signing key anywhere: nixpkgs signs every
  # module (in-tree and out-of-tree, e.g. ryzen-smu) with kmodigest, a one-off ECDSA
  # cert recovered from that module's own digest, so it vouches for that exact module
  # and nothing else. Boot an image with this host's module certs inserted (a cheap
  # relink of the shared kernel build), so only these modules can ever load.
  system.systemBuilderCommands =
    let
      inherit (config.boot.kernelPackages) kernel rebuildImage;
      image = rebuildImage {
        inherit (kernel) target;
        inherit (config.system) modulesTree;
      };
    in
    lib.mkAfter ''
      ln -sf -- ${image}/${kernel.target} $out/kernel
    '';

  # Only modules with a cert in the image above load. Disables hibernation unless the
  # host also sets `lockdown_hibernate` (see the patch above).
  boot.kernelParams = [ "lockdown=integrity" ];

  # Built into linux-cachyos-dori as an extra module
  hardware.cpu.amd.ryzen-smu.enable = true;

  boot.kernelModules = [ "ntsync" ];
}
