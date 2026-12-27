# pidfan (../../../../../pidfan): PID fan control, on the workstations. What it controls and how
# it's tuned is in each host's pidfan.nix.
{
  config,
  lib,
  pkgs,
  utils,
  ...
}:
let
  svcConfig = config.foxDen.services.pidfan;
  json = pkgs.formats.json { };
  pidfan = lib.getExe pkgs.pidfan;

  configFile =
    pkgs.runCommand "pidfan.json" { raw = json.generate "pidfan-raw.json" svcConfig.settings; }
      ''
        ${pidfan} --check --config "$raw"
        cp "$raw" $out
      '';

  openLinkHub = svcConfig.settings ? openLinkHub;
  crosEc = lib.any (zone: zone.crosEc or false) svcConfig.settings.zones;
  run =
    args:
    utils.escapeSystemdExecArgs (
      [
        pidfan
        "--config=${configFile}"
      ]
      ++ args
    );
in
{
  options.foxDen.services.pidfan = {
    enable = lib.mkEnableOption "fan control with PID loops";
    settings = lib.mkOption {
      inherit (json) type;
      description = "pidfan's config, see pidfan/README.md";
    };
  };

  config = lib.mkIf svcConfig.enable {
    systemd.services.pidfan = {
      description = "Fan control with PID loops";
      wantedBy = [ "multi-user.target" ];
      wants = lib.optional openLinkHub "openlinkhub.service";
      after = lib.optional openLinkHub "openlinkhub.service";
      startLimitIntervalSec = 0;
      serviceConfig = {
        Type = "notify";
        ExecStart = run [ ];
        # Also when it was killed: OpenLinkHub and the EC would keep the last duty forever
        ExecStopPost = "-" + run [ "--failsafe" ];
        Restart = "always";
        RestartSec = 2;
        WatchdogSec = 30;

        # /dev/cros_ec is root's
        DynamicUser = !crosEc;
        CapabilityBoundingSet = "";
        DevicePolicy = "closed";
        DeviceAllow = lib.optional crosEc "/dev/cros_ec rw";
        IPAddressDeny = "any";
        IPAddressAllow = lib.optional openLinkHub "localhost";
        LockPersonality = true;
        MemoryDenyWriteExecute = true;
        NoNewPrivileges = true;
        PrivateTmp = true;
        ProtectClock = true;
        ProtectControlGroups = true;
        ProtectHome = true;
        ProtectHostname = true;
        ProtectKernelLogs = true;
        ProtectKernelModules = true;
        ProtectKernelTunables = true;
        ProtectSystem = "strict";
        RestrictAddressFamilies = [
          "AF_UNIX"
          "AF_INET"
        ];
        RestrictNamespaces = true;
        RestrictRealtime = true;
        SystemCallArchitectures = "native";
        SystemCallFilter = [ "@system-service" ];
      };
    };

    # Asleep, nothing would adjust the fans, so they go back to the failsafe (the EC) before
    systemd.services.pidfan-sleep = {
      description = "Stop pidfan while the machine sleeps";
      wantedBy = [ "sleep.target" ];
      before = [ "sleep.target" ];
      unitConfig.StopWhenUnneeded = true;
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${config.systemd.package}/bin/systemctl stop pidfan.service";
        ExecStop = "${config.systemd.package}/bin/systemctl start --no-block pidfan.service";
      };
    };
  };
}
