{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  servers = lib.filterAttrs (_: cfg: cfg.enable) config.foxDen.services.brickstead-server;

  worldOf = cfg: "/var/lib/${cfg.unit}";
  consoleOf = cfg: "/run/${cfg.unit}.console";

  serverToml =
    cfg:
    (pkgs.formats.toml { }).generate "server.toml" {
      inherit (cfg) description rules port;
      name = cfg.serverName;
      max_players = cfg.maxPlayers;
      # The hub sees it at a private address, no use to players
      address = "${services.getFirstFQDN config cfg}:${toString cfg.port}";
      # Browsers only find servers on the public list, as that has the hash of
      # their certificate
      public = true;
      lan = false;
      accounts = true;
      # For Prometheus, which is on the same network. They name no players, and
      # only the game's port is forwarded from the internet
      metrics = "[::]:${toString cfg.metricsPort}";
    };

  consoleCli = pkgs.writeShellScriptBin "brickstead-console" ''
    case "''${1-}" in
    ${lib.concatStrings (
      lib.mapAttrsToList (name: cfg: ''
        ${name}) unit=${cfg.unit} console=${consoleOf cfg} ;;
      '') servers
    )}
    *)
      echo "usage: brickstead-console ${lib.concatStringsSep "|" (lib.attrNames servers)} COMMAND" >&2
      exit 1
      ;;
    esac
    shift
    since=$(date '+%F %T')
    echo "$*" > "$console" || exit 1
    sleep 1
    exec journalctl -u "$unit" --since "$since" --no-pager -o cat
  '';
in
{
  options.foxDen.services.brickstead-server = lib.mkOption {
    default = { };
    description = "Brickstead worlds to join, each a server of its own";
    type = lib.types.attrsOf (
      lib.types.submodule (
        { name, ... }:
        {
          options = {
            unit = lib.mkOption {
              type = lib.types.str;
              default = "brickstead-server-${name}";
              description = "Its systemd unit, and the folder in /var/lib its world is in";
            };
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
            metricsPort = lib.mkOption {
              type = lib.types.port;
              default = 9433;
              description = "TCP port of /metrics (monitoring/prometheus/prometheus-scrape.yml has it, too)";
            };
            seed = lib.mkOption {
              type = lib.types.nullOr lib.types.ints.unsigned;
              default = null;
              description = "What a new world is made from; random if null. The world keeps its own";
            };
            rules = lib.mkOption {
              type = (pkgs.formats.toml { }).type;
              default = { };
              example = {
                mode = "survival";
              };
              description = "The world's rules, set each time it starts. Those not given stay as they are";
            };
          }
          // services.mkOptions {
            name = "a Brickstead world to join";
          };
        }
      )
    );
  };

  # Top-level keys must not depend on config, so each is built separately
  config = {
    environment.systemPackages = lib.mkIf (servers != { }) [ consoleCli ];

    # Their consoles: what's written there, they take as typed
    systemd.sockets = lib.mapAttrs' (
      _: cfg:
      lib.nameValuePair cfg.unit {
        socketConfig = {
          ListenFIFO = consoleOf cfg;
          SocketMode = "0600";
          RemoveOnStop = true;
          FlushPending = true;
        };
      }
    ) servers;

    systemd.services = lib.mkMerge (
      lib.flatten (
        lib.mapAttrsToList (_: cfg: [
          (services.make {
            svcConfig = cfg;
            inherit pkgs config;
            name = cfg.unit;
          }).config.systemd.services
          {
            ${cfg.unit} = {
              serviceConfig = {
                ExecStartPre = "${lib.getExe' pkgs.coreutils "install"} -m 0600 ${serverToml cfg} ${worldOf cfg}/server.toml";
                ExecStart = lib.concatStringsSep " " (
                  [ "${lib.getExe pkgs.brickstead-server} --world ${worldOf cfg}" ]
                  ++ lib.optional (cfg.seed != null) "--seed ${toString cfg.seed}"
                );
                DynamicUser = true;
                StateDirectory = cfg.unit;
                # Keys in here say who the server is
                StateDirectoryMode = "0700";
                Sockets = "${cfg.unit}.socket";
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
        ]) servers
      )
    );
  };
}
