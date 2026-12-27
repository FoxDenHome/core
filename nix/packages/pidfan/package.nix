{ lib, pkgs, ... }:
pkgs.buildGoModule {
  pname = "pidfan";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../pidfan;
    fileset = lib.fileset.unions [
      ../../../pidfan/go.mod
      ../../../pidfan/cmd
      ../../../pidfan/configs
      ../../../pidfan/internal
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
    description = "Fan control daemon with PID loops, for OpenLinkHub and Framework laptops";
    mainProgram = "pidfan";
  };
}
