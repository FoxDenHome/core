# LTFS for tapemgr, built against libfuse 2 (./fuse2), which nixpkgs dropped
{ pkgs, ... }:
let
  fuse2 = pkgs.callPackage ./fuse2/package.nix { };
in
pkgs.stdenv.mkDerivation rec {
  pname = "tapemgr-ltfs";
  version = "2.5.13.37";

  src = pkgs.fetchFromGitHub {
    rev = "4c0e6faae661e0bfd50bc9707f59ecd88c90b7eb";
    owner = "LinearTapeFileSystem";
    repo = "ltfs";
    hash = "sha256-w3R4euvT7sCKVBNmZMk2lG0yMJb7wH+I+YBd6TTIakc=";
    fetchSubmodules = true;
  };

  sourceRoot = "${src.name}";

  nativeBuildInputs = with pkgs; [
    pkg-config
    autoreconfHook
  ];

  buildInputs = with pkgs; [
    fuse2
    icu66
    libxml2
    libuuid
  ];

  configureFlags = [
    "--disable-snmp"
  ];
}
