{ lib, pkgs, ... }:
pkgs.buildGoModule {
  pname = "foxden-dashboard";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../dashboard;
    fileset = lib.fileset.unions [
      ../../../dashboard/go.mod
      ../../../dashboard/go.sum
      ../../../dashboard/cmd
      ../../../dashboard/internal
    ];
  };

  vendorHash = lib.trim (builtins.readFile ../../../dashboard/vendor-hash.txt);

  env.CGO_ENABLED = "0";
  ldflags = [
    "-s"
    "-w"
  ];

  meta = {
    description = "FoxDen rack dashboard";
    mainProgram = "foxden-dashboard";
  };
}
