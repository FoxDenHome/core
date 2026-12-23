{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.superbrick-server;
  world = "/var/lib/superbrick-server";
  console = "/run/superbrick-server.console";

  serverToml = (pkgs.formats.toml { }).generate "server.toml" {
    inherit (svcConfig) description;
    name = svcConfig.serverName;
    max_players = svcConfig.maxPlayers;
    port = svcConfig.port;
    # The master server sees it at a private address, no use to players
    address = "${services.getFirstFQDN config svcConfig}:${toString svcConfig.port}";
    # Browsers only find servers on the public list, as that has the hash of
    # their certificate
    public = true;
    lan = false;
    accounts = true;
  };

  consoleCli = pkgs.writeShellScriptBin "superbrick-console" ''
    since=$(date '+%F %T')
    echo "$*" > ${console} || exit 1
    sleep 1
    exec journalctl -u superbrick-server --since "$since" --no-pager -o cat
  '';
in
{
  options.foxDen.services.superbrick-server = {
    serverName = lib.mkOption {
      type = lib.types.str;
      description = "What the public list calls the server";
    };
    description = lib.mkOption {
      type = lib.types.str;
      default = "";
      description = "What the public list says about the server";
    };
    maxPlayers = lib.mkOption {
      type = lib.types.ints.positive;
      default = 16;
    };
    port = lib.mkOption {
      type = lib.types.port;
      default = 4433;
      description = "UDP port";
    };
    seed = lib.mkOption {
      type = lib.types.ints.unsigned;
      default = 1;
      description = "What the world is made from. Changing it later breaks the world";
    };
  }
  // services.mkOptions {
    name = "a SuperBrick world to join";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.make {
        inherit svcConfig pkgs config;
        name = "superbrick-server";
      }).config
      {
        environment.systemPackages = [ consoleCli ];

        # Its console: what's written here, it takes as typed
        systemd.sockets.superbrick-server = {
          socketConfig = {
            ListenFIFO = console;
            SocketMode = "0600";
            RemoveOnStop = true;
            FlushPending = true;
          };
        };

        systemd.services.superbrick-server = {
          serviceConfig = {
            ExecStartPre = "${lib.getExe' pkgs.coreutils "install"} -m 0600 ${serverToml} ${world}/server.toml";
            ExecStart = "${lib.getExe pkgs.superbrick-server} --world ${world} --seed ${toString svcConfig.seed}";
            DynamicUser = true;
            StateDirectory = "superbrick-server";
            # Keys in here say who the server is
            StateDirectoryMode = "0700";
            Sockets = "superbrick-server.socket";
            StandardInput = "socket";
            StandardOutput = "journal";
            StandardError = "journal";
            Type = "simple";
            # It saves the world when stopped
            TimeoutStopSec = "2min";
          };

          wantedBy = [ "multi-user.target" ];
        };
      }
    ]
  );
}
