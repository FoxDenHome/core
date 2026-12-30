{ lib, pkgs, ... }:
pkgs.buildGoModule (finalAttrs: {
  pname = "foxcompute";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../foxcompute;
    fileset = lib.fileset.unions [
      ../../../foxcompute/go.mod
      ../../../foxcompute/go.sum
      ../../../foxcompute/web
      ../../../foxcompute/cmd
      ../../../foxcompute/internal
    ];
  };

  # The admin page's script is TypeScript (foxcompute/web), bundled into the embedded static/
  nativeBuildInputs = [
    pkgs.esbuild
    pkgs.typescript
  ];
  preBuild = ''
    export HOME="$TMPDIR"
    tsc -p web
    esbuild web/src/app.ts --bundle --format=iife --target=es2022 --minify --outfile=internal/hub/static/app.js
  '';

  vendorHash = lib.trim (builtins.readFile ../../../foxcompute/vendor-hash.txt);

  outputs = [
    "out"
    "hub"
  ];
  subPackages = [
    "cmd/foxcompute-agent"
    "cmd/foxcompute-hub"
    "cmd/foxcompute-logins"
  ];
  env.CGO_ENABLED = "0";
  ldflags = [
    "-s"
    "-w"
  ];

  # Hosts only need the agent and foxcompute-logins. The hub also hands them to machines that don't run
  # NixOS (internal/hub/install.sh), like the servers it rents, which aren't all x86.
  postInstall = ''
    mkdir -p $hub/bin $hub/share/foxcompute
    mv $out/bin/foxcompute-hub $hub/bin/
    for program in foxcompute-agent foxcompute-logins; do
      cp $out/bin/$program $hub/share/foxcompute/$program-x86_64
      GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" \
        -o $hub/share/foxcompute/$program-aarch64 ./cmd/$program
    done
    # Go signs those for Macs, which insist on it, so nothing may change them after this
    for program in foxcompute-agent foxcompute-logins; do
      GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" \
        -o $hub/share/foxcompute/$program-macos-aarch64 ./cmd/$program
    done
  '';

  passthru.tests.logins = import ./logins-test.nix {
    pkgs = pkgs.extend (_: _: { foxcompute = finalAttrs.finalPackage; });
  };

  meta = {
    description = "Inventory and coordination of the machines Claude's agents work on, and an approval step for renting more";
    mainProgram = "foxcompute-agent";
  };
})
