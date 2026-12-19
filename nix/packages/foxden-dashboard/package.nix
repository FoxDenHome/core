{ lib, pkgs, ... }:
pkgs.buildGoModule {
  pname = "foxden-dashboard";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../dashboard;
    fileset = lib.fileset.unions [
      ../../../dashboard/go.mod
      ../../../dashboard/go.sum
      ../../../dashboard/web
      ../../../dashboard/cmd
      ../../../dashboard/internal
    ];
  };

  # The UI is TypeScript (dashboard/web), bundled into the embedded static/
  nativeBuildInputs = [
    pkgs.esbuild
    pkgs.typescript
  ];
  preBuild = ''
    export HOME="$TMPDIR"
    tsc -p web
    esbuild web/src/app.ts --bundle --format=iife --target=es2022 --minify --outfile=internal/web/static/app.js
  '';

  vendorHash = lib.trim (builtins.readFile ../../../dashboard/vendor-hash.txt);

  env.CGO_ENABLED = "0";
  ldflags = [
    "-s"
    "-w"
  ];

  meta = {
    description = "FoxDen rack dashboard";
    mainProgram = "foxden-dashboard";
  };
}
