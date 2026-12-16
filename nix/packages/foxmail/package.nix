{ lib, pkgs, ... }:
let
  src = lib.fileset.toSource {
    root = ../../../foxmail;
    fileset = lib.fileset.unions [
      ../../../foxmail/go.mod
      ../../../foxmail/go.sum
      ../../../foxmail/cmd
      ../../../foxmail/internal
      ../../../foxmail/pkg
    ];
  };
in
pkgs.buildGoModule {
  pname = "foxmail";
  version = "1.0.0";
  inherit src;

  vendorHash = lib.trim (builtins.readFile ../../../foxmail/vendor-hash.txt);

  env.CGO_ENABLED = "0";
  ldflags = [
    "-s"
    "-w"
    # The source's store hash, not core's commit: the binary only changes with its own code
    "-X github.com/FoxDenHome/core/foxmail/pkg/util.gitrev=${builtins.substring 11 12 (toString src)}"
  ];

  meta = {
    description = "Homelab SMTP relay: IP-based auth, DKIM signing, MTA-STS";
    mainProgram = "foxMail";
  };
}
