{ lib, pkgs, ... }:
let
  src = lib.fileset.toSource {
    root = ../../../superfan;
    fileset = lib.fileset.unions [
      ../../../superfan/go.mod
      ../../../superfan/go.sum
      ../../../superfan/cmd
      ../../../superfan/drivers
      ../../../superfan/util
    ];
  };
in
pkgs.buildGoModule {
  pname = "superfan";
  version = "1.0.0";
  inherit src;

  vendorHash = lib.trim (builtins.readFile ../../../superfan/vendor-hash.txt);

  ldflags = [
    "-s"
    "-w"
    # The source's store hash, not core's commit: the binary only changes with its own code
    "-X github.com/FoxDenHome/core/superfan/util.gitrev=${builtins.substring 11 12 (toString src)}"
  ];

  meta = {
    description = "Fan control for Supermicro boards over IPMI, from lm-sensors temperatures";
    mainProgram = "superfan";
  };
}
