# NetCmdr (netcmdr/): the management CLI and desktop viewer for Tripp Lite NetCommander /
# Minicom Smart IP KVM switches, for devicecerts (modules/nixos/devicecerts.nix) and the
# workstations (profiles/workstation/kvm.nix).
#   nix develop ./nix#netcmdr   Rust and Go toolchains (CI uses it)
{ lib, pkgs, ... }:
let
  root = ../../../netcmdr;
  version = (lib.importTOML (root + "/Cargo.toml")).workspace.package.version;

  # The viewer dlopens GL, xkbcommon, Wayland and X11, so they go on its RPATH.
  viewerLibraries = with pkgs; [
    libGL
    libxkbcommon
    wayland
    libx11
    libxcursor
    libxi
    libxrandr
  ];
in
pkgs.rustPlatform.buildRustPackage {
  pname = "netcmdr";
  inherit version;

  # Only Rust build inputs, to avoid needless rebuilds.
  src = lib.fileset.toSource {
    inherit root;
    fileset = lib.fileset.unions [
      (root + "/Cargo.toml")
      (root + "/Cargo.lock")
      (root + "/crates")
      # The live captures netcmdr-mgmt's tests parse.
      (root + "/research/notes/analysis/live-fixtures")
    ];
  };
  cargoLock.lockFile = root + "/Cargo.lock";

  cargoBuildFlags = [
    "-p"
    "netcmdr-cli"
    "-p"
    "netcmdr-view"
  ];
  cargoTestFlags = [
    "-p"
    "netcmdr-cli"
    "-p"
    "netcmdr-view"
    "-p"
    "netcmdr-ui"
    "-p"
    "netcmdr-mgmt"
    "-p"
    "netcmdr-proto"
    "-p"
    "netcmdr-session"
  ];

  nativeBuildInputs = [ pkgs.pkg-config ];
  # OpenSSL, not rustls; see README.md#tls.
  buildInputs = [ pkgs.openssl ] ++ viewerLibraries;

  postFixup = ''
    patchelf --add-rpath ${lib.makeLibraryPath viewerLibraries} $out/bin/netcmdr-view
  '';

  # One dev shell for Rust and Go
  passthru.devShell = pkgs.mkShell {
    nativeBuildInputs = with pkgs; [
      pkg-config
      cargo
      rustc
      clippy
      rustfmt
      go
      golangci-lint
    ];
    buildInputs = [ pkgs.openssl ] ++ viewerLibraries;

    # dlopened by the viewer.
    LD_LIBRARY_PATH = lib.makeLibraryPath viewerLibraries;
  };

  meta = {
    description = "Management CLI and KVM viewer for Tripp Lite NetCommander / Minicom Smart IP KVM switches";
    license = lib.licenses.agpl3Plus;
    mainProgram = "netcmdr";
    platforms = lib.platforms.linux;
  };
}
