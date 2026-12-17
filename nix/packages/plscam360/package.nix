# plscam360 (plscam360/): Plasma tray app for the Insta360 Link 2 webcams, on the
# workstations (profiles/workstation/camera.nix).
#   nix develop ./nix#plscam360   Go with Qt (CI uses it)
{ lib, pkgs, ... }:
let
  buildInputs = [
    pkgs.qt6.qtbase
    pkgs.qt6.qtwayland
    pkgs.kdePackages.layer-shell-qt
  ];
in
pkgs.buildGoModule {
  pname = "plscam360";
  version = "0.1.0";
  src = lib.fileset.toSource {
    root = ../../../plscam360;
    fileset = lib.fileset.unions [
      ../../../plscam360/go.mod
      ../../../plscam360/go.sum
      ../../../plscam360/cmd
      ../../../plscam360/internal
      ../../../plscam360/contrib
    ];
  };
  # Renovate regenerates it (renovate-local.json).
  vendorHash = lib.trim (builtins.readFile ../../../plscam360/vendor-hash.txt);

  subPackages = [ "cmd/plscam360" ];
  ldflags = [
    "-s"
    "-w"
  ];

  nativeBuildInputs = [
    pkgs.pkg-config
    pkgs.qt6.wrapQtAppsHook
  ];
  inherit buildInputs;
  # The Qt hook fails without qtbase, which the vendoring derivation doesn't get
  overrideModAttrs = old: {
    nativeBuildInputs = lib.remove pkgs.qt6.wrapQtAppsHook old.nativeBuildInputs;
  };

  postInstall = ''
    install -Dm644 contrib/plscam360.desktop $out/share/applications/plscam360.desktop
    install -Dm644 contrib/plscam360-autostart.desktop $out/etc/xdg/autostart/plscam360.desktop
  '';

  passthru.devShell = pkgs.mkShell {
    nativeBuildInputs = with pkgs; [
      pkg-config
      go
      golangci-lint
    ];
    inherit buildInputs;
  };

  meta = {
    description = "Plasma tray app for the Insta360 Link 2 webcams: AI tracking, privacy, position and picture";
    license = lib.licenses.lgpl3Plus;
    mainProgram = "plscam360";
    platforms = lib.platforms.linux;
  };
}
