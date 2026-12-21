{ lib, pkgs, ... }:
pkgs.buildGoModule {
  pname = "circuitjs-shortener";
  version = "1.0.0";

  src = lib.fileset.toSource {
    root = ./.;
    fileset = lib.fileset.unions [
      ./go.mod
      ./main.go
      ./main_test.go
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
    description = "CircuitJS's short URLs, as foxCaves links";
    mainProgram = "circuitjs-shortener";
  };
}
