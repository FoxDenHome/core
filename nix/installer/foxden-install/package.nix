{ pkgs, ... }:
let
  inherit (pkgs) lib;
in
pkgs.stdenvNoCC.mkDerivation {
  name = "foxden-install";
  src = ./foxden_install.py;
  dontUnpack = true;
  nativeBuildInputs = [ pkgs.makeWrapper ];
  buildInputs = [ pkgs.python3 ];
  # ZFS, Nix, nixos-install and systemd are those of the system it runs on
  installPhase = ''
    install -Dm755 $src $out/bin/foxden-install
    patchShebangs $out/bin
    wrapProgram $out/bin/foxden-install \
      --set-default FOXDEN_PXE_CERT ${../../../pxe/foxden_pxe.crt} \
      --prefix PATH : ${
        lib.makeBinPath (
          with pkgs;
          [
            coreutils
            cryptsetup
            dosfstools
            e2fsprogs
            gptfdisk
            kmod
            lvm2
            mdadm
            mkpasswd
            openssh
            openssl
            parted
            restic
            sbctl
            sbsigntool
            sops
            ssh-to-age
            util-linux
            xfsprogs
          ]
        )
      }
  '';
  meta.mainProgram = "foxden-install";
}
