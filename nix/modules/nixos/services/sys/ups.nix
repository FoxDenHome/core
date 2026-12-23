{
  lib,
  pkgs,
  config,
  hostName,
  ...
}:
let
  svcConfig = config.foxDen.services.ups;

  # Run by upssched as nutmon, with the name of the event or timer.
  # upsmon (its root half) runs SHUTDOWNCMD once told to force a shutdown.
  cmdScript = pkgs.writeShellScript "ups-cmdscript.sh" ''
    echo "UPS event: $1"
    case "$1" in
      shutdown)
        exec ${config.power.ups.package}/bin/upsmon -c fsd
        ;;
    esac
  '';
in
{
  options.foxDen.services.ups = {
    enable = lib.mkEnableOption "NUT (UPS)";
    secondsOnBattery = lib.mkOption {
      type = lib.types.ints.unsigned;
      default = 0;
      description = ''
        Seconds of time on battery to trigger shutdown (0 to disable). The host
        shuts down when the UPS reports a low battery either way.
      '';
    };
  };

  config = lib.mkIf svcConfig.enable {
    systemd.tmpfiles.rules = [
      "d /run/nut-secrets 0700 root root"
      "d /run/nut-sched 0700 nutmon nutmon"
    ];

    systemd.services.upsd-generate-passwords = {
      description = "NUT upsd random generate service passwords";
      after = [ "network.target" ];
      before = [
        "upsmon.service"
        "upsd.service"
      ];
      # Both read the password when they start, so they restart along with this
      requiredBy = [
        "upsmon.service"
        "upsd.service"
      ];
      serviceConfig = {
        Type = "oneshot";
        # Hex: NUT's protocol takes the "=" at the end of base64 as another
        # argument and refuses the login
        ExecStart = pkgs.writeShellScript "ups-secrets.sh" ''
          set -euo pipefail
          umask 077
          od -An -N32 -tx1 /dev/urandom | tr -d ' \n' > /run/nut-secrets/upsmon
        '';
        RemainAfterExit = true;
      };
      wantedBy = [ "multi-user.target" ];
    };

    # The SNMP driver gives up if it can't resolve the UPS at boot, which
    # happens whenever the NIC is slow to come up
    systemd.services.upsdrv = {
      wants = [ "network-online.target" ];
      after = [ "network-online.target" ];
      startLimitIntervalSec = 0;
      serviceConfig = {
        Restart = "on-failure";
        RestartSec = "10s";
      };
    };

    foxDen.firewall.rules = [
      {
        table = "filter";
        chain = "forward";
        action = "accept";
        source = {
          host = hostName;
        };
        destination = {
          host = "ups-rack";
          system = "landevices";
        };
        dstport = 161;
        protocol = "udp";
        comment = "snmp-${hostName}-ups-rack-allow-snmp";
      }
    ];

    power.ups = {
      enable = true;
      ups.ups-rack = {
        driver = "snmp-ups";
        port = "ups-rack.foxden.network:161";
        directives = [
          "community = ${config.lib.foxDen.snmp.ro}"
          "snmp_version = v1"
          "mibs = eaton_pw_nm2"
        ];
      };
      users = {
        upsmon = {
          passwordFile = "/run/nut-secrets/upsmon";
          upsmon = "primary";
        };
      };
      upsmon = {
        settings = {
          NOTIFYFLAG = [
            [
              "ONLINE"
              "SYSLOG+EXEC"
            ]
            [
              "ONBATT"
              "SYSLOG+EXEC"
            ]
            [
              "LOWBATT"
              "SYSLOG+EXEC"
            ]
          ];
          # SHUTDOWNCMD is nixpkgs' default, "shutdown now".
          # Never have the UPS cut its output: the other hosts, the switches
          # and the router hang off it too
          POWERDOWNFLAG = null;
          # Losing sight of the UPS (e.g. the router restarting) while it
          # reports an alarm is no reason to shut down
          ALARMCRITICAL = 0;
        };
        monitor.ups-rack = {
          type = "primary";
          user = "upsmon";
          passwordFile = "/run/nut-secrets/upsmon";
        };
      };
      schedulerRules = "${pkgs.writeText "upssched.conf" ''
        CMDSCRIPT ${cmdScript}
        PIPEFN /run/nut-sched/upssched.pipe
        LOCKFN /run/nut-sched/upssched.lock
        AT ONBATT * EXECUTE onbatt
        AT ONLINE * EXECUTE onpower
        ${
          if svcConfig.secondsOnBattery > 0 then
            "AT ONBATT * START-TIMER shutdown ${toString svcConfig.secondsOnBattery}"
          else
            ""
        }
        AT ONLINE * CANCEL-TIMER shutdown
      ''}";
    };
  };
}
