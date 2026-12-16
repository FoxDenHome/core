{ lib, pkgs, ... }:
let
  src = lib.fileset.toSource {
    root = ../../../tapemgr;
    fileset = lib.fileset.unions [
      ../../../tapemgr/go.mod
      ../../../tapemgr/go.sum
      ../../../tapemgr/cmd
      ../../../tapemgr/internal
      ../../../tapemgr/scsi
      ../../../tapemgr/storage
      ../../../tapemgr/ui
      ../../../tapemgr/util
    ];
  };
in
pkgs.buildGoModule {
  pname = "tapemgr";
  version = "1.0.0";
  inherit src;

  vendorHash = lib.trim (builtins.readFile ../../../tapemgr/vendor-hash.txt);

  # Only the tapemgr command: internal/goscsi/godefs is a code generator
  subPackages = [ "cmd/tapemgr" ];

  ldflags = [
    "-s"
    "-w"
    # The source's store hash, not core's commit: the binary only changes with its own code
    "-X github.com/FoxDenHome/core/tapemgr/util.gitrev=${builtins.substring 11 12 (toString src)}"
  ];

  meta = {
    description = "Tape library manager: encrypted backups to LTFS tapes";
    mainProgram = "tapemgr";
  };
}
