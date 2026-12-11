{
  pkgs,
  lib,
  config,
  options,
  kanidm,
  foxDenLib,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.kanidm.server;
  hostName = services.getFirstFQDN config svcConfig;
in
{
  options.foxDen.services.kanidm = with lib.types; {
    oauth2 = options.services.kanidm.provision.systems.oauth2;
    externalIPs = lib.mkOption {
      type = uniq (listOf foxDenLib.types.ip);
      default = [ ];
      description = "List of external IPs that will access kanidm internal endpoints.";
    };
    server = {
      enable = lib.mkEnableOption "kanidm server";
    }
    // (services.http.mkOptions {
      name = "Kanidm server";
    });
  };

  options.services.kanidm.provision = {
    groups = lib.mkOption {
      type = lib.types.attrsOf (
        lib.types.submodule (groupSubmod: {
          options = {
            enableUnix = lib.mkEnableOption "manage UNIX attributes";
            gidNumber = lib.mkOption {
              type = lib.types.nullOr lib.types.ints.u32;
              default = null;
              description = "GID number for UNIX group.";
            };
          };
        })
      );
    };
    persons = lib.mkOption {
      type = lib.types.attrsOf (
        lib.types.submodule (groupSubmod: {
          options = {
            enableUnix = lib.mkEnableOption "manage UNIX attributes";
            gidNumber = lib.mkOption {
              type = lib.types.nullOr lib.types.ints.u32;
              default = null;
              description = "GID number for UNIX group.";
            };
            loginShell = lib.mkOption {
              type = lib.types.nullOr lib.types.str;
              default = null;
              description = "Login shell for UNIX user.";
            };
          };
        })
      );
    };
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.make {
        name = "kanidm";
        inherit svcConfig pkgs config;
      }).config
      (services.make {
        name = "kanidm-pre";
        inherit svcConfig pkgs config;
      }).config
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "http-kanidm";
        dynamicUser = false;
        extraConfig =
          { defaultTarget, ... }:
          ''
            location ~ ^/v1/(auth|self|credential|jwk|reauth|oauth2)(/|$) {
              ${defaultTarget}
            }

            location /v1/ {
              allow 192.168.0.0/16;
              allow 172.16.0.0/12;
              allow 10.0.0.0/8;
              allow 127.0.0.0/8;
              allow fd00::/8;
              allow ::1/128;
              ${lib.concatStringsSep "\n" (map (ip: "allow ${ip};") kanidm.externalIPs)}
              deny all;

              ${defaultTarget}
            }
          '';
        target = ''
          proxy_pass https://127.0.0.1:8443;
          proxy_ssl_verify off;
          # OAuth2 resume responses carry large Set-Cookie headers
          proxy_buffer_size 32k;
          # busy_buffers_size defaults to 2x buffer_size and must fit in proxy_buffers minus one
          proxy_buffers 4 32k;
        '';
      }).config
      {
        sops.secrets."kanidm-admin-password" = config.lib.foxDen.sops.mkIfAvailable {
          mode = "0400";
          owner = "kanidm";
          group = "kanidm";
        };

        sops.secrets."kanidm-idm_admin-password" = config.lib.foxDen.sops.mkIfAvailable {
          mode = "0400";
          owner = "kanidm";
          group = "kanidm";
        };

        services.kanidm = {
          provision = config.lib.foxDen.sops.mkIfAvailable {
            enable = true;

            adminPasswordFile = config.sops.secrets."kanidm-admin-password".path;
            idmAdminPasswordFile = config.sops.secrets."kanidm-idm_admin-password".path;

            autoRemove = true;

            systems.oauth2 = kanidm.oauth2;
            groups = {
              login-users = {
                present = true;
                enableUnix = true;
                gidNumber = 4242;
                overwriteMembers = true;
                members = [
                  "doridian"
                  "wizzy"
                ];
              };
              superadmins = {
                present = true;
                enableUnix = true;
                gidNumber = 4269;
                overwriteMembers = true;
                members = [
                  "doridian"
                  "wizzy"
                ];
              };
            };
            persons = {
              doridian = {
                present = true;
                enableUnix = true;
                gidNumber = 2006;
                loginShell = "/usr/bin/fish";
                displayName = "Doridian";
                mailAddresses = [ "doridian@foxden.network" ];
              };
              doridian2 = {
                present = true;
                displayName = "Doridian2";
                mailAddresses = [ "doridian2@foxden.network" ];
              };
              wizzy = {
                present = true;
                enableUnix = true;
                gidNumber = 2010;
                displayName = "Wizzy";
                mailAddresses = [ "wizzy@foxden.network" ];
              };
            };
          };
          server.enable = true;
          server.settings =
            let
              certBase = "/var/lib/foxden/http-kanidm/acme";
              certFiles = config.lib.foxDen.http.getCertFiles svcConfig;
            in
            {
              version = "2";

              origin = "https://${hostName}";
              domain = hostName;
              # For application passwords (e.g. syncthing-webdav), with the same certificate as HTTPS
              ldapbindaddress = "[::]:636";

              tls_chain = "${certBase}/${certFiles.cert}";
              tls_key = "${certBase}/${certFiles.key}";

              http_client_address_info.x-forward-for = [
                "127.0.0.1"
                "127.0.0.0/8"
              ];
            };
        };

        foxDen.hosts.hosts.${svcConfig.host}.interfaces.default.firewall.ingressAcceptRules = [
          {
            protocol = "tcp";
            source = "10.0.0.0/8";
            port = 636;
            comment = "kanidm-ldaps";
          }
          {
            protocol = "tcp";
            source = "fd2c:f4cb:63be::/48";
            port = 636;
            comment = "kanidm-ldaps";
          }
        ];

        systemd.services.http-kanidm = {
          serviceConfig = {
            User = "kanidm";
            Group = "kanidm";
          };
        };

        systemd.services.kanidm-pre = {
          serviceConfig = {
            ExecStart = [
              "${pkgs.coreutils}/bin/mkdir -p /var/lib/kanidm/backups"
            ];
            StateDirectory = "kanidm";
            Type = "oneshot";
            RemainAfterExit = true;
            Restart = "no";
            User = "kanidm";
            Group = "kanidm";
          };
        };

        systemd.services.kanidm = {
          after = [ "kanidm-pre.service" ];
          requires = [ "kanidm-pre.service" ];

          serviceConfig = {
            BindReadOnlyPaths = [
              "/var/lib/foxden/http-kanidm/acme"
            ];
            StateDirectory = "kanidm";
          };
        };

        environment.persistence."/nix/persist/kanidm" = {
          hideMounts = true;
          directories = [
            {
              directory = "/var/lib/kanidm";
              user = "kanidm";
              group = "kanidm";
              mode = "u=rwx,g=,o=";
            }
          ];
        };
      }
    ]
  );
}
