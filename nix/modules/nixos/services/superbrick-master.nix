{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.superbrick-master;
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

  args = lib.escapeShellArgs (
    [
      # Passkeys are tied to this host name: changing it locks everyone out
      "--origin"
      "${proto}://${services.getFirstFQDN config svcConfig}"
      "--listen"
      listen
      "--data"
      "/var/lib/superbrick-master"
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
    exec ${lib.getExe pkgs.superbrick-master} ${args} --invite
  '';
in
{
  options.foxDen.services.superbrick-master = {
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
    name = "SuperBrick's master server, and the game in the browser";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "http-superbrick-master";
        target = "proxy_pass http://${listen};";
      }).config
      (services.make {
        inherit svcConfig pkgs config;
        name = "superbrick-master";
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

        systemd.services.superbrick-master = {
          confinement.packages = [ pkgs.superbrick-web ];

          serviceConfig = {
            ExecStart = "${lib.getExe pkgs.superbrick-master} ${args}";
            DynamicUser = true;
            StateDirectory = "superbrick-master";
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
            "superbrick-master.service"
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
