# Built from ../../../nvfw-mirror with uv2nix: the dependencies are uv.lock's, so
# Renovate's uv.lock updates need no hash here
{
  lib,
  pkgs,
  pyproject-nix,
  uv2nix,
  pyproject-build-systems,
  ...
}:
let
  inherit (pkgs.callPackages pyproject-nix.build.util { }) mkApplication;

  workspace = uv2nix.lib.workspace.loadWorkspace { workspaceRoot = ../../../nvfw-mirror; };

  # Pure Python: wheels are enough, no build-system overrides needed
  overlay = workspace.mkPyprojectOverlay { sourcePreference = "wheel"; };

  pythonSet =
    (pkgs.callPackage pyproject-nix.build.packages {
      python = pkgs.python312;
    }).overrideScope
      (
        lib.composeManyExtensions [
          pyproject-build-systems.overlays.default
          overlay
        ]
      );
in
mkApplication {
  venv = pythonSet.mkVirtualEnv "nvfw-mirror-env" workspace.deps.default;
  package = pythonSet.nvfw-mirror;
}
