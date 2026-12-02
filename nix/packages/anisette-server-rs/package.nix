{ lib, pkgs, ... }:
let
  src = pkgs.applyPatches {
    name = "anisette-server-rs-source";
    src = pkgs.fetchFromGitHub {
      owner = "fdkevin0";
      repo = "anisette-server-rs";
      rev = "7c82eec1c68c743e86005932c834c18ee7545f1e";
      hash = "sha256-ipRYky+duUGQdRAEy7uvbj8v1oWz2Nhpc3IB1JX/0Zs=";
    };
    patches = [
      # What SideStore needs from the macOS backend: accept SideSign's hex
      # identifiers, fall back to the usual Mac routing for standard V3 clients,
      # and present the "Mac OS X;" profile GSA's edge still accepts
      ./sidestore-macos.patch
    ];
  };
in
pkgs.rustPlatform.buildRustPackage {
  pname = "anisette-server-rs";
  version = "0.2.1-unstable-2026-11-30";
  inherit src;

  cargoLock.lockFile = "${src}/Cargo.lock";

  cargoBuildFlags = [
    "-p"
    "anisette-server"
  ];
  cargoTestFlags = [
    "-p"
    "anisette"
    "-p"
    "anisette-server"
  ];

  nativeBuildInputs = with pkgs; [
    cmake
    ninja
    pkg-config
    rustPlatform.bindgenHook
  ];
  # rustls' aws-lc-sys links the system AWS-LC under nixpkgs
  buildInputs = [ pkgs.aws-lc ];
  # Unicorn's 128-bit cmpxchg helpers call into libatomic
  env.RUSTFLAGS = "-C link-arg=-latomic";
  dontUseCmakeConfigure = true;
  dontUseNinjaBuild = true;
  dontUseNinjaInstall = true;
  dontUseNinjaCheck = true;

  meta = {
    description = "Anisette V1/V3 server running pinned Apple ADI binaries in Unicorn";
    homepage = "https://github.com/fdkevin0/anisette-server-rs";
    license = lib.licenses.gpl2Only;
    platforms = [ "x86_64-linux" ];
    mainProgram = "anisette-server";
  };
}
