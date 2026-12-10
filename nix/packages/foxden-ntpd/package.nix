{ lib, pkgs, ... }:
pkgs.buildGoModule {
  pname = "foxden-ntpd";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../ntpd;
    fileset = lib.fileset.unions [
      ../../../ntpd/go.mod
      ../../../ntpd/cmd
      ../../../ntpd/internal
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
    description = "FoxDen NTP server for the UniFi console";
    mainProgram = "foxden-ntpd";
  };
}
