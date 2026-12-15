{ lib, pkgs, ... }:
let
  subnets = [
    "2a0e:7d44:f000::/40"
    "2a0e:8f02:21c0::/44"
  ];
  location = {
    country = "US";
    state = "US-WA";
    city = "Seattle";
  };

  geofeedData =
    (lib.concatMapStringsSep "\n" (
      subnet: "${subnet},${location.country},${location.state},${location.city},"
    ) subnets)
    + "\n";

  geofeedText = ''
    # Doridian Network geofeed according to RFC 8805
    # Number of networks: ${toString (lib.length subnets)}
    # Content SHA256 hash (excluding comments): ${builtins.hashString "sha256" geofeedData}
  ''
  + geofeedData
  + "# End of file\n";
in
pkgs.stdenvNoCC.mkDerivation {
  name = "doridian-website";
  version = "1.0.0";

  # The page itself, and fox.run (the game in the rainbow) from foxrun/web.
  src = lib.fileset.toSource {
    root = ../../..;
    fileset = lib.fileset.unions [
      ./files
      ../../../foxrun/web/src
      ../../../foxrun/web/tsconfig.json
    ];
  };

  nativeBuildInputs = [
    pkgs.esbuild
    pkgs.typescript
  ];

  buildPhase = ''
    runHook preBuild
    export HOME="$TMPDIR"
    tsc -p foxrun/web
    esbuild foxrun/web/src/main.ts --bundle --format=iife --target=es2022 \
      --minify --sourcemap --outfile=runner.js
    runHook postBuild
  '';

  installPhase = ''
    runHook preInstall
    mkdir -p $out
    cp ${pkgs.writers.writeText "geofeed" geofeedText} $out/geofeed.csv
    cp -r nix/packages/doridian-website/files/* $out/
    cp runner.js runner.js.map $out/
    runHook postInstall
  '';
}
