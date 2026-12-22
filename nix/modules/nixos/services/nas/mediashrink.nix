{
  pkgs,
  foxDenLib,
  lib,
  config,
  ...
}:
let
  svcConfig = config.foxDen.services.mediashrink;
  stateDir = "/var/lib/mediashrink";
in
{
  options.foxDen.services.mediashrink = {
    paths = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      description = "Directories whose films get re-encoded in place";
    };
    workDir = lib.mkOption {
      type = lib.types.str;
      description = "Scratch space for a few whole films. Best neither backed up nor snapshotted";
    };
    encoder = lib.mkOption {
      type = lib.types.enum [
        "nvenc"
        "x265"
      ];
      default = if config.foxDen.nvidia.enable then "nvenc" else "x265";
      defaultText = lib.literalExpression ''if config.foxDen.nvidia.enable then "nvenc" else "x265"'';
      description = "What encodes: nvenc (the GPU) is much faster, x265 makes smaller files";
    };
    extraArgs = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "More options for mediashrink run";
    };
  }
  // foxDenLib.services.mkOptions {
    name = "mediashrink (re-encodes films to HEVC, started by hand)";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (foxDenLib.services.make {
        inherit pkgs config svcConfig;
        name = "mediashrink";
        gpu = true;
      }).config
      {
        foxDen.services.mediashrink.host = lib.mkDefault "";

        environment.systemPackages = [ pkgs.mediashrink ];

        users.users.mediashrink = {
          isSystemUser = true;
          group = "share";
        };

        # Not wanted by anything: it replaces files, so it only runs when asked to
        # (systemctl start mediashrink). It picks up where it was stopped.
        systemd.services.mediashrink = {
          description = "Re-encode films to HEVC";
          confinement.packages = [ pkgs.mediashrink ];
          # A deploy must not throw away hours of encoding
          restartIfChanged = false;
          serviceConfig = {
            Type = "exec";
            Restart = "no";
            User = "mediashrink";
            Group = "share";
            UMask = "0002";
            # The new files get the originals' owner. Needs the host's user IDs.
            AmbientCapabilities = [ "CAP_CHOWN" ];
            CapabilityBoundingSet = [ "CAP_CHOWN" ];
            PrivateUsers = lib.mkForce false;
            PrivateNetwork = true;
            Nice = 19;
            CPUSchedulingPolicy = "idle";
            IOSchedulingClass = "idle";
            BindPaths = [
              stateDir
              svcConfig.workDir
            ]
            ++ svcConfig.paths;
            ExecStart = lib.escapeShellArgs (
              [
                (lib.getExe pkgs.mediashrink)
                "--state"
                stateDir
                "--work"
                "${svcConfig.workDir}/work"
                "run"
                "--replace"
                "--encoder"
                svcConfig.encoder
              ]
              ++ svcConfig.extraArgs
              ++ svcConfig.paths
            );
          };
        };

        systemd.tmpfiles.rules = [ "d ${svcConfig.workDir} 0700 mediashrink share" ];

        environment.persistence."/nix/persist/mediashrink" = {
          hideMounts = true;
          directories = [
            {
              directory = stateDir;
              user = "mediashrink";
              group = "share";
              mode = "u=rwx,g=rx,o=";
            }
          ];
        };
      }
    ]
  );
}
