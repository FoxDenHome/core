{ lib, pkgs, ... }:
let
  src = lib.fileset.toSource {
    root = ../../../oauth-jit-radius;
    fileset = lib.fileset.unions [
      ../../../oauth-jit-radius/go.mod
      ../../../oauth-jit-radius/go.sum
      ../../../oauth-jit-radius/cmd
      ../../../oauth-jit-radius/pkg
    ];
  };
in
pkgs.buildGoModule {
  pname = "oauth-jit-radius";
  version = "1.0.0";
  inherit src;

  vendorHash = lib.trim (builtins.readFile ../../../oauth-jit-radius/vendor-hash.txt);

  ldflags = [
    "-s"
    "-w"
    # The source's store hash, not core's commit: the binary only changes with its own code
    "-X github.com/FoxDenHome/core/oauth-jit-radius/pkg/util.gitrev=${
      builtins.substring 11 12 (toString src)
    }"
  ];

  meta = {
    description = "RADIUS server handing out just-in-time credentials after an OAuth login";
    mainProgram = "oauth-jit-radius";
  };
}
