{ lib, pkgs, ... }:
pkgs.buildGoModule {
  pname = "foxden-pxed";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../pxe;
    fileset = lib.fileset.unions [
      ../../../pxe/go.mod
      ../../../pxe/cmd
      ../../../pxe/internal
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
    description = "FoxDen network boot server for the UniFi console";
    mainProgram = "foxden-pxed";
  };
}
