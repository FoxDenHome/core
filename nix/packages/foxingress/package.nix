{ lib, pkgs, ... }:
let
  src = lib.fileset.toSource {
    root = ../../../foxingress;
    fileset = lib.fileset.unions [
      ../../../foxingress/go.mod
      ../../../foxingress/go.sum
      ../../../foxingress/cmd
      ../../../foxingress/config
      ../../../foxingress/conn
      ../../../foxingress/e2e
      ../../../foxingress/internal
      ../../../foxingress/util
    ];
  };
in
pkgs.buildGoModule {
  pname = "foxingress";
  version = "1.0.0";
  inherit src;

  vendorHash = lib.trim (builtins.readFile ../../../foxingress/vendor-hash.txt);

  env.CGO_ENABLED = "0";
  ldflags = [
    "-s"
    "-w"
    # The source's store hash, not core's commit: the binary only changes with its own code
    "-X github.com/FoxDenHome/core/foxingress/util.gitrev=${builtins.substring 11 12 (toString src)}"
  ];

  meta = {
    description = "Host-based HTTP(S)/QUIC router that routes by Host header or SNI";
    mainProgram = "foxIngress";
  };
}
