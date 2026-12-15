{ lib, pkgs, ... }:
pkgs.buildGoModule {
  pname = "foxrun-relay";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../foxrun;
    fileset = lib.fileset.unions [
      ../../../foxrun/go.mod
      ../../../foxrun/cmd
      ../../../foxrun/internal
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
    description = "Relay for fox.run multiplayer rooms";
    mainProgram = "foxrun-relay";
  };
}
