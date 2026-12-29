{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.brickstead-hub;
  proto = if svcConfig.tls.enable then "https" else "http";
  listen = "127.0.0.1:8080";
  # What players send with /report, a folder each, to read without sudo: the
  # state directory is closed to everyone
  reportsDir = "/var/lib/brickstead-reports";
  reportsGroup = "brickstead-reports";

  # Fastly fetches files when they're first asked for. This asks for them all
  # beforehand, as browsers do, so that no player waits for that
  warmCdn = pkgs.writeShellApplication {
    name = "brickstead-warm-cdn";
    runtimeInputs = [
      pkgs.curl
      pkgs.findutils
    ];
    text = ''
      cd ${pkgs.brickstead-web}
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
      "/var/lib/brickstead-hub"
      "--game"
      "${pkgs.brickstead-web}"
      "--reports"
      reportsDir
      "--behind-proxy"
    ]
    ++ lib.optional (!svcConfig.registration) "--no-registration"
    ++ lib.optionals (svcConfig.cdn != null) [
      "--cdn"
      svcConfig.cdn
    ]
    ++ lib.optionals (svcConfig.email != null) [
      "--mail-server"
      "${config.lib.foxDen.mailerHost}:2525"
      "--mail-from"
      "Brickstead <${svcConfig.email}>"
    ]
    ++ lib.concatMap (server: [
      "--own-server"
      server
    ]) svcConfig.ownServers
    ++ lib.concatMap (key: [
      "--official"
      key
    ]) svcConfig.officialServers
  );

  # (Not for `brickstead-invite`, which has no need of the token.) %d is where
  # systemd puts it
  issuesArgs = lib.optionalString (
    svcConfig.issues != null
  ) " --issues ${lib.escapeShellArg svcConfig.issues} --issues-token %d/issues-token";

  inviteCli = pkgs.writeShellScriptBin "brickstead-invite" ''
    exec ${lib.getExe pkgs.brickstead-hub} ${args} --invite
  '';
in
{
  options.foxDen.services.brickstead-hub = {
    registration = lib.mkEnableOption "making an account without an invite (brickstead-invite prints one)";
    cdn = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      description = ''
        Where browsers get the game's large files instead: it has to have
        /game/ and /sounds/ from here (cdn/foxden-cdn.vcl).
      '';
    };
    email = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      description = ''
        Where mail to activate accounts and sign in comes from, by way of
        foxMail: the host's email.allowedFrom has to have it. Without one
        nobody can make an account.
      '';
    };
    issues = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "https://git.foxden.network/FoxDen/Brickstead-reports";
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
    officialServers = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = ''
        Keys of the game servers that get a checkmark in the list. They print
        theirs when they start ("server key"); it's public, and stays the same
        for as long as the world folder has its server-key.
      '';
    };
  }
  // services.http.mkOptions {
    name = "Brickstead's hub (accounts and the server list), and the game in the browser";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "http-brickstead-hub";
        target = "proxy_pass http://${listen};";
      }).config
      (services.make {
        inherit svcConfig pkgs config;
        name = "brickstead-hub";
      }).config
      {
        # Making an account and signing in, which browsers do: games and servers
        # ask for the rest, and couldn't solve a challenge
        foxDen.services.brickstead-hub.anubis = {
          enable = true;
          # (The default policy lets anything through that isn't like a browser)
          botPolicy = "CHALLENGE_EVERYONE";
          routes = [
            "= /register"
            "= /api/register"
            "= /account"
            "/api/login/"
          ];
        };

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

        systemd.services.brickstead-hub = {
          confinement.packages = [ pkgs.brickstead-web ];

          serviceConfig = {
            ExecStart = "${lib.getExe pkgs.brickstead-hub} ${args}${issuesArgs}";
            DynamicUser = true;
            StateDirectory = "brickstead-hub";
            StateDirectoryMode = "0700";
            SupplementaryGroups = [ reportsGroup ];
            BindPaths = [ reportsDir ];
            Type = "simple";
            Restart = "always";
          };

          wantedBy = [ "multi-user.target" ];
        };

        # The accounts, from when the game was called SuperBrick: a copy, so the
        # old ones are there if it goes wrong. Can go once that's been deployed
        systemd.services.brickstead-hub-copy = {
          unitConfig.ConditionPathExists = [
            "/var/lib/private/superbrick-hub"
            "!/var/lib/private/brickstead-hub"
          ];
          after = [ "superbrick-hub.service" ];
          before = [ "brickstead-hub.service" ];
          requiredBy = [ "brickstead-hub.service" ];
          serviceConfig.Type = "oneshot";
          # (In two steps, so that half a copy is never taken for all of it)
          script = ''
            cd /var/lib/private
            rm -rf brickstead-hub.part
            cp -aT superbrick-hub brickstead-hub.part
            mv -T brickstead-hub.part brickstead-hub
          '';
        };
      }
      (lib.mkIf (svcConfig.issues != null) {
        sops.secrets.brickstead-issues-token = config.lib.foxDen.sops.mkIfAvailable {
          # (What the game was called when it was put there)
          key = "superbrick-issues-token";
          restartUnits = [ "brickstead-hub.service" ];
        };
        systemd.services.brickstead-hub.serviceConfig.LoadCredential =
          config.lib.foxDen.sops.mkIfAvailable "issues-token:${config.sops.secrets.brickstead-issues-token.path}";
      })
      (lib.mkIf (svcConfig.cdn != null) {
        # On each new version, and daily, as Fastly drops what's rarely used
        systemd.services.brickstead-warm-cdn = {
          after = [
            "brickstead-hub.service"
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
