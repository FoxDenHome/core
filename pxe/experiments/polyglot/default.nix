# The polyglot, and the firmware to try it on (README.md). nixpkgs is pinned here
# and not taken from the flake, so that this keeps building as it was tested.
{
  nixpkgs ? fetchTarball {
    url = "https://github.com/NixOS/nixpkgs/archive/23bf3288d87fd6d46b0f2ef6e7050b770839f5d6.tar.gz";
    sha256 = "sha256-NxW4dvb9hbBje56jymYsBWiG0ychvcbDJknuLDnO7zE=";
  },
}:
let
  pkgs = import nixpkgs { system = "x86_64-linux"; };
  arm = pkgs.pkgsCross.aarch64-multiplatform;

  # The EBC instruction set and PE output as macros for fasmg
  fasmg-ebc = pkgs.fetchFromGitHub {
    owner = "pbatard";
    repo = "fasmg-ebc";
    rev = "ba44720d3578ae4b18546146d436666a84f02590";
    hash = "sha256-eGglZWgw3PfVgFQy8gnwYCv8T0nhy/Zuha26idqK508=";
  };

  mkIpxe =
    p: dir:
    p.ipxe.override {
      embedScript = ./demo.ipxe;
      enableDefaultPlatformTargets = false;
      additionalTargets."${dir}/snponly.efi" = null;
      firmwareBinary = "snponly.efi";
    };
in
rec {
  ipxe-x64 = mkIpxe pkgs "bin-x86_64-efi";
  ipxe-aa64 = mkIpxe arm "bin-arm64-efi";

  # What the TFTP server hands out: polyglot.efi, and a script per architecture
  # that shows which iPXE is asking
  tftp = pkgs.runCommand "polyglot-tftp" { nativeBuildInputs = [ pkgs.fasmg ]; } ''
    mkdir $out
    cp ${./polyglot.asm} polyglot.asm
    cp ${ipxe-x64}/snponly.efi x64.efi
    cp ${ipxe-aa64}/snponly.efi aa64.efi
    INCLUDE=${fasmg-ebc}/include fasmg polyglot.asm $out/polyglot.efi
    for arch in x86_64 arm64; do
      printf '#!ipxe\necho POLYGLOT: fetched the %s-only second stage over TFTP\nexit 0\n' $arch > $out/next-$arch.ipxe
    done
  '';

  fw-x64 = pkgs.OVMF.fd;
  # Has no EBC interpreter, so it refuses the polyglot
  fw-aa64 = arm.OVMF.fd;
  fw-aa64-ebc =
    (arm.OVMF.overrideAttrs (old: {
      postPatch = (old.postPatch or "") + ''
        chmod -R u+w ArmVirtPkg
        sed -i '0,/BootGraphicsResourceTableDxe.inf/s||&\n  MdeModulePkg/Universal/EbcDxe/EbcDxe.inf|' ArmVirtPkg/ArmVirtQemu.dsc
        sed -i '0,/AcpiTableDxe.inf/s||&\n  INF MdeModulePkg/Universal/EbcDxe/EbcDxe.inf|' ArmVirtPkg/ArmVirtQemuFvMain.fdf.inc
        grep -q EbcDxe ArmVirtPkg/ArmVirtQemu.dsc
        grep -q EbcDxe ArmVirtPkg/ArmVirtQemuFvMain.fdf.inc
      '';
    })).fd;
}
