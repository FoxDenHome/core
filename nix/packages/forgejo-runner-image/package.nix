# The job image of the Forgejo runners' `nix` label (modules/nixos/services/forgejo/runner.nix).
# It holds no store paths itself, only links into the host's /nix/store, which the
# runner mounts read-only: the host has to keep `passthru.contents` alive.
{ pkgs, lib, ... }:
let
  tools = pkgs.buildEnv {
    name = "forgejo-runner-image-tools";
    paths = with pkgs; [
      bashInteractive
      binutils
      bzip2
      cacert
      cmake
      coreutils
      curl
      diffutils
      file
      findutils
      gawk
      gcc
      gh
      git
      git-lfs
      gnugrep
      gnumake
      gnused
      gnutar
      go
      golangci-lint
      gzip
      hostname
      jq
      nix
      nodejs
      openssh
      patch
      pkg-config
      procps
      python3
      rsync
      sops
      unzip
      util-linux
      uv
      wget
      which
      xz
      zstd
    ];
    pathsToLink = [
      "/bin"
      "/etc/ssl"
      "/libexec"
      "/share"
    ];
    ignoreCollisions = true;
  };

  # What downloaded binaries (uv's and PlatformIO's Pythons, npm's prebuilt
  # tools, Playwright's Chromium) link against, found through nix-ld
  libraries = pkgs.buildEnv {
    name = "forgejo-runner-image-libraries";
    paths = map lib.getLib (
      with pkgs;
      [
        alsa-lib
        at-spi2-atk
        at-spi2-core
        cairo
        cups
        dbus
        expat
        fontconfig
        freetype
        glib
        libdrm
        libgbm
        libx11
        libxcb
        libxcomposite
        libxdamage
        libxext
        libxfixes
        libxi
        libxkbcommon
        libxrandr
        nspr
        nss
        openssl
        pango
        stdenv.cc.cc
        systemd
        zlib
      ]
    );
    pathsToLink = [ "/lib" ];
    ignoreCollisions = true;
  };

  # Chromium crashes without any font
  fonts = pkgs.makeFontsConf { fontDirectories = [ pkgs.dejavu_fonts ]; };

  nixConf = pkgs.writeText "nix.conf" ''
    experimental-features = nix-command flakes
    show-trace = true
  '';

  caBundle = "${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt";
in
pkgs.dockerTools.buildLayeredImage {
  name = "localhost/forgejo-runner-image";
  # Tagged with its own hash (the default), so a new image is a new label
  includeStorePaths = false;

  extraCommands = ''
    mkdir -p bin etc/nix etc/ssl/certs lib64 nix/store nix/var/nix/daemon-socket root run tmp usr/bin var/tmp
    chmod 1777 tmp var/tmp
    # The runner puts the actions there
    ln -s ../run var/run
    ln -s ${tools}/bin/sh bin/sh
    ln -s ${tools}/bin/bash bin/bash
    ln -s ${tools}/bin/env usr/bin/env
    ln -s ${pkgs.nix-ld}/libexec/nix-ld lib64/ld-linux-x86-64.so.2
    ln -s ${caBundle} etc/ssl/certs/ca-certificates.crt
    ln -s ${caBundle} etc/ssl/certs/ca-bundle.crt
    ln -s ${nixConf} etc/nix/nix.conf
    echo 'root:x:0:0:root:/root:/bin/bash' > etc/passwd
    echo 'root:x:0:' > etc/group
  '';

  config = {
    Cmd = [ "/bin/bash" ];
    WorkingDir = "/root";
    Env = [
      "PATH=${tools}/bin:/usr/bin:/bin"
      "HOME=/root"
      "USER=root"
      "LANG=C.UTF-8"
      "NIX_REMOTE=daemon"
      "NIX_SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt"
      "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt"
      "NIX_LD=${pkgs.stdenv.cc.bintools.dynamicLinker}"
      "NIX_LD_LIBRARY_PATH=${libraries}/lib"
      "FONTCONFIG_FILE=${fonts}"
    ];
  };

  passthru.contents = [
    tools
    libraries
    fonts
    nixConf
    pkgs.cacert
    pkgs.nix-ld
    pkgs.stdenv.cc.bintools.libc
  ];
}
