# SheetFox (sheetfox/): the static viewer in share/sheetfox and the ingest server,
# run by foxDen.services.sheetfox
{ lib, pkgs, ... }:
let
  packageJson = lib.importJSON ../../../sheetfox/package.json;
  src = lib.fileset.toSource {
    root = ../../../sheetfox;
    fileset = ../../../sheetfox;
  };
in
pkgs.buildNpmPackage {
  pname = packageJson.name;
  inherit (packageJson) version;
  inherit src;

  # Straight from package-lock.json: Renovate's lockfile updates need no hash here
  npmDeps = pkgs.importNpmLock { npmRoot = src; };
  npmConfigHook = pkgs.importNpmLock.npmConfigHook;

  nativeBuildInputs = [ pkgs.makeWrapper ];

  # `npm run build` writes the static viewer (library included) to dist/,
  # `build:server` bundles the ingest server into dist-server/
  postBuild = ''
    npm run build:server
  '';

  installPhase = ''
    runHook preInstall
    mkdir -p $out/share $out/lib $out/bin
    cp -r dist $out/share/sheetfox
    cp -r dist-server $out/lib/sheetfox-server
    makeWrapper ${pkgs.nodejs}/bin/node $out/bin/sheetfox-server \
      --add-flags $out/lib/sheetfox-server/server.mjs \
      --set-default SHEETFOX_STATIC_DIR $out/share/sheetfox
    runHook postInstall
  '';

  meta.mainProgram = "sheetfox-server";
}
