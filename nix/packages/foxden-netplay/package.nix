{ lib, pkgs, ... }:
pkgs.buildGoModule {
  pname = "foxden-netplay";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../netplay;
    fileset = lib.fileset.unions [
      ../../../netplay/go.mod
      ../../../netplay/cmd
      ../../../netplay/internal
    ];
  };

  # Standard library only
  vendorHash = null;

  env.CGO_ENABLED = "0";
  ldflags = [
    "-s"
    "-w"
  ];

  meta = {
    description = "Signaling, STUN and meeting server for the decomps' online play";
    mainProgram = "foxden-netplay";
  };
}
