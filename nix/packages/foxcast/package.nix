# foxCast (foxcast/): AirPlay and Google Cast sender, on the workstations
# (profiles/workstation/apple.nix).
#   nix develop ./nix#foxcast   Go with GStreamer and Qt (CI uses it)
{ lib, pkgs, ... }:
let
  gst = pkgs.gst_all_1;
  # Loaded at runtime by the capture/encode pipelines (pipewiresrc comes from pipewire)
  gstPlugins = [
    gst.gst-plugins-base
    gst.gst-plugins-good
    gst.gst-plugins-bad
    gst.gst-plugins-ugly
    gst.gst-libav
    pkgs.pipewire
  ];
  buildInputs = [
    gst.gstreamer
    pkgs.fdk_aac
    pkgs.qt6.qtbase
    pkgs.qt6.qtwayland
    pkgs.kdePackages.layer-shell-qt
  ]
  ++ gstPlugins;
in
pkgs.buildGoModule {
  pname = "foxcast";
  version = "0.1.0";
  src = lib.fileset.toSource {
    root = ../../../foxcast;
    fileset = lib.fileset.unions [
      ../../../foxcast/go.mod
      ../../../foxcast/go.sum
      ../../../foxcast/cmd
      ../../../foxcast/internal
      ../../../foxcast/contrib
    ];
  };
  # Renovate regenerates it (renovate-local.json).
  vendorHash = lib.trim (builtins.readFile ../../../foxcast/vendor-hash.txt);

  subPackages = [
    "cmd/foxCast"
    "cmd/foxCast-test-receiver"
  ];
  tags = [ "fdk_aac" ];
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

  # The end-to-end tests listen on sockets and run GStreamer pipelines
  doCheck = false;

  preFixup = ''
    qtWrapperArgs+=(--prefix GST_PLUGIN_SYSTEM_PATH_1_0 : "$GST_PLUGIN_SYSTEM_PATH_1_0")
  '';

  postInstall = ''
    install -Dm644 contrib/foxcast.desktop $out/share/applications/foxcast.desktop
    install -Dm644 contrib/foxcast-autostart.desktop $out/etc/xdg/autostart/foxcast.desktop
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
    description = "AirPlay sender: screen mirroring and video playback to Apple TVs and AirPlay speakers";
    license = lib.licenses.lgpl3Plus;
    mainProgram = "foxCast";
    platforms = lib.platforms.linux;
  };
}
