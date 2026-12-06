{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;
  svcConfig = config.foxDen.services.homebridge;

  gpu = config.foxDen.amdgpu.enable;

  # The plugin's own ffmpeg (ffmpeg-for-homebridge) has no VA-API. This one
  # does, and libfdk_aac for HomeKit's AAC-ELD livestream audio
  ffmpeg = pkgs.ffmpeg-headless.override {
    withVaapi = true;
    withFdkAac = true;
    withUnfree = true;
  };

  # Turns the plugin's libx264 transcodes into VA-API ones (files/homebridge-ffmpeg-vaapi.sh)
  videoProcessor = pkgs.writeShellApplication {
    name = "homebridge-ffmpeg";
    text =
      builtins.replaceStrings [ "@ffmpeg@" "@device@" ] [ "${ffmpeg}/bin/ffmpeg" "/dev/dri/renderD128" ]
        (builtins.readFile ../../../files/homebridge-ffmpeg-vaapi.sh);
  };
in
{
  options.foxDen.services.homebridge = services.http.mkOptions {
    name = "HomeBridge";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.make {
        inherit
          svcConfig
          pkgs
          config
          gpu
          ;
        name = "homebridge";
      }).config
      {
        services.homebridge = {
          enable = true;
          uiSettings = {
            port = 80;
          };
          settings = {
            bridge.name = "FoxDen HomeBridge";
            # Merged by `platform` into the platform the UI keeps (with the
            # controllers and feature options), so only what's set here is nix's
            platforms = [
              {
                platform = "UniFi Protect";
                # Required by the module; what the UI calls it (the log prefix)
                name = "UniFi Protect";
                videoProcessor = lib.getExe videoProcessor;
              }
            ];
          };
        };

        # preStart calls install/rm/ln from PATH
        systemd.services.homebridge.confinement.packages = [
          pkgs.coreutils
          videoProcessor
        ];

        environment.persistence."/nix/persist/homebridge" = {
          hideMounts = true;
          directories = [
            "/var/lib/homebridge"
          ];
        };
      }
    ]
  );
}
