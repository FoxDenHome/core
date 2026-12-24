# The job image of the Forgejo runners' `nix` label (modules/nixos/services/forgejo/runner.nix).
# It holds no store paths itself, only links into the host's /nix/store, which the
# runner mounts read-only: the host has to keep `passthru.contents` alive.
{
  pkgs,
  lib,
  nixpkgs,
  ...
}:
let
  # For a step with an id: its output `jwt` becomes a token for the given audience
  # (needs enable-openid-connect). The one in FoxDen/runner-image does the same.
  get-actions-jwt = pkgs.writeShellApplication {
    name = "get-actions-jwt";
    runtimeInputs = with pkgs; [
      curl
      jq
    ];
    text = ''
      jwt="$(curl -fsS -H "Authorization: bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
        "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$1" | jq -er .value)"
      echo "::add-mask::$jwt"
      echo "jwt=$jwt" >> "$FORGEJO_OUTPUT"
    '';
  };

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
      get-actions-jwt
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
      rustup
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

  # Libraries that Rust crates look for with pkg-config. A repository that needs
  # more brings its own dev shell.
  devLibraries = pkgs.buildEnv {
    name = "forgejo-runner-image-dev-libraries";
    paths = map lib.getDev (
      with pkgs;
      [
        alsa-lib
        libopus
        libusb1
        openssl
        soapysdr
        systemd # libudev
      ]
    );
    pathsToLink = [
      "/lib/pkgconfig"
      "/share/pkgconfig"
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
    # Also for programs that don't pass NIX_REMOTE on, like Renovate
    store = daemon
  '';

  # `nix shell nixpkgs#...` takes the host's nixpkgs, so mostly what's in its store
  registry = pkgs.writeText "registry.json" (
    builtins.toJSON {
      version = 2;
      flakes = [
        {
          from = {
            type = "indirect";
            id = "nixpkgs";
          };
          to = {
            type = "path";
            path = nixpkgs.outPath;
          };
        }
      ];
    }
  );

  passwd = pkgs.writeText "passwd" ''
    root:x:0:0:root:/root:/bin/bash
    nobody:x:65534:65534:nobody:/var/empty:/bin/false
  '';
  group = pkgs.writeText "group" ''
    root:x:0:
    nogroup:x:65534:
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
    ln -s ${registry} etc/nix/registry.json
    ln -s ${pkgs.tzdata}/share/zoneinfo/Etc/UTC etc/localtime
    # Files, as jobs may add users
    install -m 644 ${passwd} etc/passwd
    install -m 644 ${group} etc/group
  '';

  config = {
    Cmd = [ "/bin/bash" ];
    WorkingDir = "/root";
    Env = [
      "PATH=${tools}/bin:/usr/bin:/bin"
      "HOME=/root"
      "USER=root"
      "TZ=Etc/UTC"
      "LANG=C.UTF-8"
      "NIX_REMOTE=daemon"
      "NIX_SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt"
      "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt"
      "NIX_LD=${pkgs.stdenv.cc.bintools.dynamicLinker}"
      "NIX_LD_LIBRARY_PATH=${libraries}/lib"
      "FONTCONFIG_FILE=${fonts}"
      "PKG_CONFIG_PATH=${devLibraries}/lib/pkgconfig:${devLibraries}/share/pkgconfig"
    ];
  };

  passthru.contents = [
    tools
    libraries
    devLibraries
    fonts
    nixConf
    registry
    pkgs.cacert
    pkgs.nix-ld
    pkgs.tzdata
    pkgs.stdenv.cc.bintools.libc
  ];
}
