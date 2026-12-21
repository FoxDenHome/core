{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;
  svcConfig = config.foxDen.services.nasweb;

  thumbnailerListen = "127.0.0.1:4190";
  shareKey = "/var/lib/foxden/nasweb/share.key";
  # Generated once; replacing it ends every share link
  makeShareKey = pkgs.writeShellScript "nasweb-share-key" ''
    if [ ! -s ${shareKey} ]; then
      umask 077
      ${pkgs.coreutils}/bin/head -c 16 /dev/urandom > ${shareKey}.new
      ${pkgs.coreutils}/bin/mv ${shareKey}.new ${shareKey}
    fi
  '';
  vipsBin = lib.getBin pkgs.vips;
  ffmpegBin = lib.getBin pkgs.ffmpeg-headless;
  gitBin = lib.getBin pkgs.gitMinimal;
  thumbnailer = pkgs.writers.writePython3Bin "nasweb-thumbnailer" {
    flakeIgnore = [ "E501" ];
  } (builtins.readFile ./nasweb-thumbnailer.py);
  templates = pkgs.runCommand "nasweb-templates" { } ''
    cp -r ${./templates} $out
    chmod -R u+w $out
    substituteInPlace $out/nasweb_header.html --replace-fail '@extraLinks@' ${lib.escapeShellArg (lib.optionalString svcConfig.emulator.enable ''<li><a href="/_jsindex-static/emu/library.html">Recently played games</a></li>'')}
  '';
  # Public like the rest of /_jsindex-static/ (auth only guards location /, so the ROMs stay behind it).
  # ^~ beats the generic /_jsindex-static/ prefix and regex locations.
  # add_header in a location drops the server's, so the cached locations repeat the security headers.
  emuLocation = securityHeaderConfig: ''
    location ^~ /_jsindex-static/emu/ {
      alias /emu/;
      gzip_static on;
      default_type application/octet-stream;
      types {
        text/html html;
        text/css css;
        application/javascript js;
        application/wasm wasm;
        image/svg+xml svg;
        image/png png;
        text/plain LICENSE;
      }
      # The player itself inherits the server's headers (Cache-Control: no-cache)

      # play.js puts the pinned versions into these URLs (?v=), so they can be cached long
      location ^~ /_jsindex-static/emu/cores/ {
        alias /emu/cores/;
        gzip_static on;
        types {
          application/javascript js;
          application/wasm wasm;
        }
        ${securityHeaderConfig}
        add_header Cache-Control "public, max-age=2592000, immutable" always;
      }

      location = /_jsindex-static/emu/nostalgist.js {
        alias /emu/nostalgist.js;
        gzip_static on;
        types {
          application/javascript js;
        }
        ${securityHeaderConfig}
        add_header Cache-Control "public, max-age=2592000, immutable" always;
      }
    }
  '';
in
{
  options.foxDen.services.nasweb = {
    root = lib.mkOption {
      type = lib.types.path;
      description = "Root directory to serve files from";
    };
    emulator.enable = lib.mkEnableOption "in-browser retro game emulation (Play buttons for ROMs)";
  }
  // (services.http.mkOptions {
    name = "NAS web interface";
  });

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "nasweb";
        modules = [
          pkgs.foxindex
        ];
        # Behind the login: listings, and share links of what's in them
        target = ''
          foxindex on;
          foxindex_share_links on;
        '';
        extraConfig =
          { securityHeaderConfig, ... }:
          ''
            foxindex_header ${templates}/nasweb_header.html;
            foxindex_ignore /tmp;
            foxindex_grid on;
            foxindex_thumbs /_jsindex-static/_thumb/;
            ${lib.optionalString svcConfig.emulator.enable "foxindex_emu /_jsindex-static/emu/;"}
            foxindex_share_key ${shareKey};
            foxindex_share_revocations /var/lib/foxden/nasweb/share-revocations;

            root /data;

            # Public: listed, but no share links (anyone may fetch these anyway)
            location /pub/ {
              satisfy any;
              allow 0.0.0.0/0;
              allow ::0/0;
              foxindex on;
            }

            include ${pkgs.foxindex.nginxConf};

            # Share links: the token is the access
            location /_share/ {
              foxindex_share_view on;
            }
            location ~ ^/_jsindex-static/_share/(.+)$ {
              internal;
              alias /$1;
            }

            ${lib.optionalString svcConfig.emulator.enable (emuLocation securityHeaderConfig)}

            # foxindex checks access (login or share token), then redirects here
            location ^~ /_jsindex-static/_thumb/ {
              internal;
              proxy_pass http://${thumbnailerListen};
              proxy_read_timeout 300s;
            }
          '';
      }).config
      {
        systemd.services.nasweb = {
          confinement.packages = [
            pkgs.foxindex.www
            pkgs.foxindex.nginxConf
            templates
          ]
          ++ lib.optional svcConfig.emulator.enable pkgs.foxden-emu;

          serviceConfig = {
            ExecStartPre = [ makeShareKey ];
            BindReadOnlyPaths = [
              "${svcConfig.root}:/data"
            ]
            ++ lib.optional svcConfig.emulator.enable "${pkgs.foxden-emu}/share/foxden-emu:/emu";
          };
        };
      }
      (services.mkNamed "nasweb-thumbnailer" { inherit svcConfig pkgs config; }).config
      {
        systemd.services.nasweb-thumbnailer = {
          confinement.packages = [
            vipsBin
            ffmpegBin
          ]
          ++ lib.optional svcConfig.emulator.enable gitBin;

          environment = {
            THUMB_ROOT = "/data";
            LISTEN = thumbnailerListen;
            VIPSTHUMBNAIL = "${vipsBin}/bin/vipsthumbnail";
            FFMPEG = "${ffmpegBin}/bin/ffmpeg";
          }
          // lib.optionalAttrs svcConfig.emulator.enable {
            # Box art lists of libretro-thumbnails (see nasweb-thumbnailer.py)
            GIT = "${gitBin}/bin/git";
          };

          serviceConfig = {
            DynamicUser = true;
            # Persisted (/var/cache/private), the cache prunes entries unused for 90 days
            CacheDirectory = "foxden/nasweb-thumbnailer";
            BindReadOnlyPaths = [
              "${svcConfig.root}:/data"
            ];
            ExecStart = "${thumbnailer}/bin/nasweb-thumbnailer";
            Nice = 10;
            IOSchedulingClass = "best-effort";
            IOSchedulingPriority = 7;
          };

          wantedBy = [ "multi-user.target" ];
        };
      }
    ]
  );
}
