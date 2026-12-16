{ lib, pkgs, ... }:
let
  src = lib.fileset.toSource {
    root = ../../../backupmgr;
    fileset = lib.fileset.unions [
      ../../../backupmgr/go.mod
      ../../../backupmgr/cmd
      ../../../backupmgr/restic
      ../../../backupmgr/util
    ];
  };
in
pkgs.buildGoModule {
  pname = "backupmgr";
  version = "1.0.0";
  inherit src;

  # No dependencies outside the standard library (no go.sum). Give it a
  # vendor-hash.txt (and add it to renovate-local.json) if that changes.
  vendorHash = null;

  ldflags = [
    "-s"
    "-w"
    # The source's store hash, not core's commit: the binary only changes with its own code
    "-X github.com/FoxDenHome/core/backupmgr/util.gitrev=${builtins.substring 11 12 (toString src)}"
  ];

  meta = {
    description = "Runs restic backups and prunes from one config";
    mainProgram = "backupmgr";
  };
}
