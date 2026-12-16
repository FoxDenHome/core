{ lib, pkgs, ... }:
let
  packageJson = lib.importJSON ../../../e621dumper/package.json;
  # Its own store path, so the revision below only changes with its files
  src = lib.fileset.toSource {
    root = ../../../e621dumper;
    fileset = ../../../e621dumper;
  };
in
pkgs.buildNpmPackage {
  pname = packageJson.name;
  inherit (packageJson) version;
  inherit src;

  # Straight from package-lock.json: Renovate's lockfile updates need no hash here
  npmDeps = pkgs.importNpmLock { npmRoot = src; };
  npmConfigHook = pkgs.importNpmLock.npmConfigHook;

  # nixbuild writes it into dist/lib/version.js
  GIT_REVISION = builtins.substring 11 12 (toString src);
  npmBuildScript = "nixbuild";
}
