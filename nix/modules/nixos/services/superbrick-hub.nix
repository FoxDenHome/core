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

  # (Not for `superbrick-invite`, which has no need of the token.) %d is where
  # systemd puts it
  issuesArgs = lib.optionalString (
    svcConfig.issues != null
  ) " --issues ${lib.escapeShellArg svcConfig.issues} --issues-token %d/issues-token";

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
    issues = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "https://git.foxden.network/FoxDen/SuperBrick-reports";
      description = ''
        A repository on a Forgejo in which to file what players report, too.
        Takes a token with the scope write:issue, as the secret
        superbrick-issues-token.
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

        systemd.services.superbrick-hub = {
          confinement.packages = [ pkgs.superbrick-web ];

          serviceConfig = {
            ExecStart = "${lib.getExe pkgs.superbrick-hub} ${args}${issuesArgs}";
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
      (lib.mkIf (svcConfig.issues != null) {
        sops.secrets.superbrick-issues-token = config.lib.foxDen.sops.mkIfAvailable {
          restartUnits = [ "superbrick-hub.service" ];
        };
        systemd.services.superbrick-hub.serviceConfig.LoadCredential =
          config.lib.foxDen.sops.mkIfAvailable "issues-token:${config.sops.secrets.superbrick-issues-token.path}";
      })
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
