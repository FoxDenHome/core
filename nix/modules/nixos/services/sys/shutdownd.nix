# shutdownd: lets HomeAssistant shut this machine down. It
# listens on TCP 6666 (mTLS) and only takes requests signed by server.pem;
# POST /shutdown schedules a poweroff in a minute, POST /abort cancels it.
{
  lib,
  pkgs,
  config,
  ...
}:
let
  svcConfig = config.foxDen.services.shutdownd;
  stateDir = "/var/lib/shutdownd";
in
{
  options.foxDen.services.shutdownd = {
    enable = lib.mkEnableOption "shutdownd (shutdown on request from HomeAssistant)";
    serverCert = lib.mkOption {
      type = lib.types.path;
      default = ../../../../files/shutdownd/server.pem;
      description = "Certificate of the client allowed to trigger shutdowns (shutdownd's server.pem)";
    };
  };

  config = lib.mkIf svcConfig.enable {
    users.users.shutdownd = {
      isSystemUser = true;
      group = "shutdownd";
    };
    users.groups.shutdownd = { };

    networking.firewall.allowedTCPPorts = [ 6666 ];

    # cert.pem is shutdownd's own identity (key + certificate), generated on first start
    environment.persistence."/nix/persist/system".directories = [
      {
        directory = stateDir;
        user = "shutdownd";
        group = "shutdownd";
        mode = "u=rwx,g=,o=";
      }
    ];

    systemd.services.shutdownd = {
      description = "shutdownd";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" ];
      environment.SHUTDOWND_CONFIG_DIR = stateDir;
      preStart = ''
        install -m 0644 ${svcConfig.serverCert} ${stateDir}/server.pem
      '';
      serviceConfig = {
        User = "shutdownd";
        Group = "shutdownd";
        ExecStart = lib.getExe pkgs.shutdownd;
        Restart = "always";
        RestartSec = 1;
        StateDirectory = "shutdownd";
        StateDirectoryMode = "0700";
        UMask = "0077";
        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        PrivateDevices = true;
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectControlGroups = true;
        RestrictAddressFamilies = [
          "AF_UNIX"
          "AF_INET"
          "AF_INET6"
        ];
      };
      unitConfig.StartLimitIntervalSec = 0;
    };

    systemd.services.shutdownd-run = {
      description = "shutdownd runner";
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${config.systemd.package}/bin/shutdown -P +1";
        ExecStop = "${config.systemd.package}/bin/shutdown -c";
      };
      unitConfig.StartLimitIntervalSec = 0;
    };

    security.polkit = {
      enable = true;
      extraConfig = ''
        polkit.addRule(function(action, subject) {
          if (action.id === "org.freedesktop.systemd1.manage-units" &&
              action.lookup("unit") === "shutdownd-run.service" &&
              subject.user === "shutdownd") {
            return polkit.Result.YES;
          }
        });
      '';
    };
  };
}
