{
  config,
  lib,
  pkgs,
  systemArch,
  nix-cachyos-kernel,
  ...
}:
let
  # Same as linux-cachyos-dori: the "cachyos" scheduler (BORE), tuned for zen4.
  cachyPackages = nix-cachyos-kernel.legacyPackages.${systemArch}.linuxPackages-cachyos-bore-zen4;

  # Compiles through ccache when the build sandbox has the nix-cache host's
  # ccache dir (see services/nix-cache.nix), and plainly anywhere else. The
  # output doesn't depend on it, so the kernel stays one derivation for all.
  # random_seed: cc-wrapper's -frandom-seed changes with every derivation.
  ccacheDir = config.foxDen.nixCache.ccacheDir;
  ccacheStdenv = pkgs.ccacheStdenv.override {
    inherit (pkgs) stdenv;
    extraConfig = ''
      if [ -d ${ccacheDir} ] && [ -w ${ccacheDir} ]; then
        export CCACHE_DIR=${ccacheDir}
        export CCACHE_UMASK=007
        export CCACHE_COMPRESS=1
        export CCACHE_MAXSIZE=30G
        export CCACHE_SLOPPINESS=random_seed
        export CCACHE_BASEDIR="$NIX_BUILD_TOP"
        export CCACHE_NOHASHDIR=1
      else
        export CCACHE_DISABLE=1
      fi
    '';
  };
in
{
  # One patched kernel for every workstation, so nix-cache builds it once.
  boot.kernelPackages = cachyPackages.extend (
    final: prev: {
      kernel = prev.kernel.override {
        stdenv = ccacheStdenv;
        patches = [
          # min_brightness = 1 for the Framework 16 NE160QDM-NZ6 panel (capefox), so the
          # lowest step isn't off. Matched by DMI + panel ID, so a no-op elsewhere.
          ../../files/kernel/framework16_backlight_quirk.patch
          # `lockdown_hibernate` param: allow hibernation under lockdown (only for swap
          # inside LUKS). Does nothing unless the param is set.
          ../../files/kernel/lockdown_hibernate.patch
        ];
        structuredExtraConfig = with lib.kernel; {
          # zstd modules like CachyOS's defconfig, which nixpkgs' common config
          # overrides with xz: far cheaper to compress (thousands of modules per
          # build with autoModules) and to load.
          MODULE_COMPRESS_XZ = lib.mkForce no;
          MODULE_COMPRESS_ZSTD = yes;

          # Build-time decoder self-test (CachyOS defconfig turns it on). Its bzImage
          # step needs sources the -dev output drops, so rebuildImage below fails.
          X86_DECODER_SELFTEST = no;

          # Easy Anti-Cheat Linux v2, as in CachyOS's linux-cachyos-eac PKGBUILD.
          # Lockdown in integrity mode no matter the cmdline.
          LOCK_DOWN_KERNEL_FORCE_NONE = no;
          LOCK_DOWN_KERNEL_FORCE_INTEGRITY = yes;
          LOCK_DOWN_KERNEL_FORCE_CONFIDENTIALITY = no;
          BPF_LSM = yes;
          # Signed modules only, and only keys built into the image (the kmodigest
          # certs below): no MOKs, and nothing added to the secondary keyring unless
          # a built-in key signed it.
          MODULE_SIG_FORCE = yes;
          INTEGRITY_MACHINE_KEYRING = lib.mkForce no;
          INTEGRITY_CA_MACHINE_KEYRING = lib.mkForce no;
          INTEGRITY_CA_MACHINE_KEYRING_MAX = lib.mkForce no;
          SECONDARY_TRUSTED_KEYRING_SIGNED_BY_BUILTIN = yes;
          # ACPI tables from the (unsigned) initrd load before lockdown can stop them
          ACPI_TABLE_UPGRADE = no;
          # Would split IOMMU groups the hardware does not isolate
          PCI_ACS_OVERRIDE = no;
          # HIBERNATION stays: capefox hibernates via lockdown_hibernate (see above)
        };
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
  boot.kernelParams = [
    "lockdown=integrity"
    # EAC Linux v2: kexec would leave the TPM measurements describing another kernel
    "sysctl.kernel.kexec_load_disabled=1"
  ];

  # Built into linux-cachyos-dori as an extra module
  hardware.cpu.amd.ryzen-smu.enable = true;

  boot.kernelModules = [ "ntsync" ];
}
