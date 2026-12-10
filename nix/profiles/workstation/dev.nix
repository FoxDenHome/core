# Toolchains and libraries for the decomp/recomp projects (MegaFuse, Fuse64) and
# 3DS homebrew. The general dev tools (gcc, clang, cmake, rustup, ...) are in home.nix.
{ lib, pkgs, ... }:
let
  # Decomp Makefiles call mips-linux-gnu-as/ld/objcopy; nixpkgs names them
  # mips-unknown-linux-gnu-*. Big-endian, for N64 ROMs.
  mipsBinutils = pkgs.pkgsCross.mips-linux-gnu.buildPackages.binutils-unwrapped;
  mipsLinuxGnu = pkgs.runCommand "mips-linux-gnu-binutils" { } ''
    mkdir -p $out/bin
    for tool in ${mipsBinutils}/bin/mips-unknown-linux-gnu-*; do
      ln -s "$tool" "$out/bin/mips-linux-gnu-''${tool##*/mips-unknown-linux-gnu-}"
    done
  '';

  # Linked into the profile with their headers and .pc files, so pkg-config and
  # CMake find them outside a nix-shell (see PKG_CONFIG_PATH below)
  devLibs = with pkgs; [
    alsa-lib
    libdatachannel
    libepoxy
    mupen64plus
    openssl
    pacman
    SDL2
    zlib
  ];

  profile = "/etc/profiles/per-user/doridian";
  pkgConfigPath = "${profile}/lib/pkgconfig:${profile}/share/pkgconfig";
in
{
  # mupen64plus' plugin API headers, at /etc/profiles/per-user/doridian/include
  environment.pathsToLink = [ "/include" ];

  # nixpkgs' copy calls its download agents by /usr/bin paths that don't exist
  # here, and makepkg wants an absolute path to an executable (it tests -x)
  environment.etc."makepkg.conf".source = pkgs.runCommand "makepkg.conf" { } ''
    sed -e 's|/usr/bin/curl|${lib.getExe pkgs.curl}|g' \
      -e 's|/usr/bin/rsync|${lib.getExe pkgs.rsync}|g' \
      -e 's|/usr/bin/scp|${pkgs.openssh}/bin/scp|g' \
      ${pkgs.pacman}/etc/makepkg.conf > $out
  '';

  # devkitPro's Makefiles find the toolchain through these
  environment.sessionVariables = rec {
    DEVKITPRO = "${pkgs.devkitARM}/opt/devkitpro";
    DEVKITARM = "${DEVKITPRO}/devkitARM";
  };

  # Prebuilt binaries (pip manylinux wheels, uv's Python, IDO recomp, emsdk) get the
  # defaults; these add what Rust/SDL games dlopen (winit, wgpu, cpal)
  programs.nix-ld.libraries = with pkgs; [
    alsa-lib
    libGL
    libxkbcommon
    SDL2
    vulkan-loader
    wayland
    xorg.libX11
    xorg.libXcursor
    xorg.libXi
    xorg.libXrandr
  ];

  home-manager.users.doridian =
    { lib, ... }:
    {
      home.packages =
        (with pkgs; [
          mipsLinuxGnu
          devkitARM
          # tools/build-web.sh wants this exact version as the wasm-bindgen crate
          wasm-bindgen-cli
          # clang has compiler-rt; these add its linker, symbolizer and profdata/cov
          lld
          llvm
          zig
        ])
        ++ map lib.getDev devLibs;

      systemd.user.sessionVariables.PKG_CONFIG_PATH = pkgConfigPath;
      home.sessionVariables.PKG_CONFIG_PATH = pkgConfigPath;
    };
}
