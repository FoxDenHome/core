{ lib, pkgs, ... }:
let
  src = lib.fileset.toSource {
    root = ../../../uds-proxy;
    fileset = lib.fileset.unions [
      ../../../uds-proxy/go.mod
      ../../../uds-proxy/go.sum
      ../../../uds-proxy/cmd
      ../../../uds-proxy/peercred
      ../../../uds-proxy/proxy
      ../../../uds-proxy/util
    ];
  };
in
pkgs.buildGoModule {
  pname = "uds-proxy";
  version = "0.1.0";
  inherit src;

  vendorHash = lib.trim (builtins.readFile ../../../uds-proxy/vendor-hash.txt);

  ldflags = [
    "-s"
    "-w"
    # The source's store hash, not core's commit: the binary only changes with its own code
    "-X github.com/FoxDenHome/core/uds-proxy/util.gitrev=${builtins.substring 11 12 (toString src)}"
  ];

  meta = {
    description = "Proxies a Unix domain socket to a TCP/HTTPS backend";
    mainProgram = "uds-proxy";
  };
}
