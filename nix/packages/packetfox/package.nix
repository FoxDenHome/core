{ lib, pkgs, ... }:
pkgs.buildGoModule {
  pname = "packetfox";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../packetfox;
    fileset = lib.fileset.unions [
      ../../../packetfox/go.mod
      ../../../packetfox/go.sum
      ../../../packetfox/web
      ../../../packetfox/cmd
      ../../../packetfox/internal
    ];
  };

  # The UI is TypeScript (packetfox/web), bundled into the embedded static/
  nativeBuildInputs = [
    pkgs.esbuild
    pkgs.typescript
  ];
  preBuild = ''
    export HOME="$TMPDIR"
    tsc -p web
    esbuild web/src/app.ts --bundle --format=iife --target=es2022 --minify --outfile=internal/web/static/app.js
  '';

  vendorHash = lib.trim (builtins.readFile ../../../packetfox/vendor-hash.txt);

  env.CGO_ENABLED = "0";
  ldflags = [
    "-s"
    "-w"
    # pfox-agent runs with capabilities, so it must not look tcpdump up in PATH
    "-X main.tcpdumpPath=${pkgs.tcpdump}/bin/tcpdump"
  ];

  meta = {
    description = "PacketFox: network-wide packet capture and path tracing";
    mainProgram = "pfox";
  };
}
