{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.superbrick-hub;
  proto = if svcConfig.tls.enable then "https" else "http";
  listen = "127.0.0.1:8080";
  # What players send with /report, a folder each, to read without sudo: the
  # state directory is closed to everyone
  reportsDir = "/var/lib/superbrick-reports";
  reportsGroup = "superbrick-reports";

  # Fastly fetches files when they're first asked for. This asks for them all
  # beforehand, as browsers do, so that no player waits for that
  warmCdn = pkgs.writeShellApplication {
    name = "superbrick-warm-cdn";
    runtimeInputs = [
      pkgs.curl
      pkgs.findutils
    ];
    text = ''
      cd ${pkgs.superbrick-web}
      find -L game sounds -type f \( -name '*.wasm' -o -name '*.ogg' \) -printf '${svcConfig.cdn}/%p\n' |
        xargs -P 8 -n 1 curl -sSf -o /dev/null --retry 5 --retry-all-errors --retry-delay 30 -H 'Accept-Encoding: br'
    '';
  };

  # Up to 0.2.5 it was called the master server, in its folders too: moves
  # them, with the accounts, their key and the certificate. This can go once
  # it has run
  fromMaster = pkgs.writeShellApplication {
    name = "superbrick-hub-from-master";
    text = ''
      for unit in superbrick-master http-superbrick-master; do
        if systemctl is-active --quiet "$unit"; then
          echo "$unit is still running" >&2
          exit 1
        fi
      done

      # DynamicUser keeps the folders in private/, with links to them
      move() {
        if [ -d "/var/lib/private/$1" ]; then
          # Fails if there is one already: which has the accounts is not
          # for this to say
          mv -vT --no-clobber "/var/lib/private/$1" "/var/lib/private/$2"
          [ ! -e "/var/lib/private/$1" ]
        fi
        if [ -L "/var/lib/$1" ]; then
          rm "/var/lib/$1"
        fi
      }
      move superbrick-master superbrick-hub
      move foxden/http-superbrick-master foxden/http-superbrick-hub

      # The database last: without it the rest is not looked for
      for file in key db-wal db-shm db; do
        old="/var/lib/private/superbrick-hub/master"
        new="/var/lib/private/superbrick-hub/hub"
        case "$file" in
          key) old="$old-key" new="$new-key" ;;
          *) old="$old.$file" new="$new.$file" ;;
        esac
        if [ -e "$old" ]; then
          mv -vT --no-clobber "$old" "$new"
          [ ! -e "$old" ]
        fi
      done
    '';
  };

  args = lib.escapeShellArgs (
    [
      # Passkeys are tied to this host name: changing it locks everyone out
      "--origin"
      "${proto}://${services.getFirstFQDN config svcConfig}"
      "--listen"
      listen
      "--data"
      "/var/lib/superbrick-hub"
      "--game"
      "${pkgs.superbrick-web}"
      "--reports"
      reportsDir
      "--behind-proxy"
    ]
    ++ lib.optional (!svcConfig.registration) "--no-registration"
    ++ lib.optionals (svcConfig.cdn != null) [
      "--cdn"
      svcConfig.cdn
    ]
    ++ lib.concatMap (server: [
      "--own-server"
      server
    ]) svcConfig.ownServers
  );

  inviteCli = pkgs.writeShellScriptBin "superbrick-invite" ''
    exec ${lib.getExe pkgs.superbrick-hub} ${args} --invite
  '';
in
{
  options.foxDen.services.superbrick-hub = {
    registration = lib.mkEnableOption "making an account without an invite (superbrick-invite prints one)";
    cdn = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      description = ''
        Where browsers get the game's large files instead: it has to have
        /game/ and /sounds/ from here (cdn/foxden-cdn.vcl).
      '';
    };
    ownServers = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = ''
        Game servers (host:port) to list even though their names lead to
        private addresses from here. Others with such are refused.
      '';
    };
  }
  // services.http.mkOptions {
    name = "SuperBrick's hub (accounts and the server list), and the game in the browser";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "http-superbrick-hub";
        target = "proxy_pass http://${listen};";
      }).config
      (services.make {
        inherit svcConfig pkgs config;
        name = "superbrick-hub";
      }).config
      {
        environment.systemPackages = [ inviteCli ];

        users.groups.${reportsGroup} = { };
        services.kanidm.unix.settings.kanidm.map_group = [
          {
            "local" = reportsGroup;
            "with" = "superadmins";
          }
        ];

        environment.persistence."/nix/persist/foxden/services" = {
          hideMounts = true;
          directories = [
            {
              directory = reportsDir;
              user = "root";
              group = reportsGroup;
              # What's made in it is the group's too (setgid)
              mode = "u=rwx,g=rwxs,o=";
            }
          ];
        };

        systemd.services.superbrick-hub-from-master = rec {
          before = [
            "superbrick-hub.service"
            "http-superbrick-hub.service"
          ];
          # Neither starts, to make folders of its own, unless this worked
          requiredBy = before;
          unitConfig.RequiresMountsFor = [
            "/var/lib/private"
            "/var/lib/foxden"
          ];
          serviceConfig = {
            Type = "oneshot";
            RemainAfterExit = true;
            ExecStart = lib.getExe fromMaster;
          };
        };

        systemd.services.superbrick-hub = {
          confinement.packages = [ pkgs.superbrick-web ];

          serviceConfig = {
            ExecStart = "${lib.getExe pkgs.superbrick-hub} ${args}";
            DynamicUser = true;
            StateDirectory = "superbrick-hub";
            StateDirectoryMode = "0700";
            SupplementaryGroups = [ reportsGroup ];
            BindPaths = [ reportsDir ];
            Type = "simple";
            Restart = "always";
          };

          wantedBy = [ "multi-user.target" ];
        };
      }
      (lib.mkIf (svcConfig.cdn != null) {
        # On each new version, and daily, as Fastly drops what's rarely used
        systemd.services.superbrick-warm-cdn = {
          after = [
            "superbrick-hub.service"
            "nginx.service"
            "network-online.target"
          ];
          wants = [ "network-online.target" ];
          wantedBy = [ "multi-user.target" ];
          startAt = "daily";
          serviceConfig = {
            Type = "exec";
            ExecStart = lib.getExe warmCdn;
            DynamicUser = true;
          };
        };
      })
    ]
  );
}
