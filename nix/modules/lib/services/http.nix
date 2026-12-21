{ nixpkgs, foxDenLib, ... }:
let
  services = foxDenLib.services;
  eSA = nixpkgs.lib.strings.escapeShellArg;

  mkOauthConfig = (
    {
      config,
      svcConfig,
      oAuthCallbackUrl ? "/oauth2/callback",
      oAuthGroup ? "login-users",
      oAuthExtraScopes ? [ ],
      oAuthAbsoluteRedirectUrls ? [ ],
      ...
    }:
    let
      host = foxDenLib.hosts.getByName config svcConfig.host;
      baseUrlPrefix = if svcConfig.tls.enable then "https://" else "http://";
      baseUrls = nixpkgs.lib.lists.uniqueStrings (
        nixpkgs.lib.flatten (
          map (
            iface:
            map (dns: "${baseUrlPrefix}${dns}") (
              nixpkgs.lib.filter (dns: !nixpkgs.lib.hasPrefix "*." dns) iface.dns.fqdns
            )
          ) (nixpkgs.lib.attrsets.attrValues host.interfaces)
        )
      );

      imageFileObj =
        if svcConfig.oAuth.imageFile != null then
          {
            # Interpolation copies to the store; toString would redeploy on every push
            imageFile = "${svcConfig.oAuth.imageFile}";
          }
        else
          { };
    in
    {
      present = true;
      public = true;
      removeOrphanedClaimMaps = true;
      displayName = svcConfig.oAuth.displayName;
      originUrl = (map (url: "${url}${oAuthCallbackUrl}") baseUrls) ++ oAuthAbsoluteRedirectUrls;
      originLanding = nixpkgs.lib.lists.head baseUrls;

      scopeMaps."${oAuthGroup}" = [
        "preferred_username"
        "email"
        "openid"
        "profile"
      ]
      ++ oAuthExtraScopes;
    }
    // imageFileObj
  );

  mkOauthProxy = (
    inputs@{
      config,
      svcConfig,
      pkgs,
      ...
    }:
    let
      name = inputs.name;
      serviceName = "oauth2-proxy-${name}";

      svc = services.mkNamed serviceName inputs;
      cmd = (eSA "${pkgs.oauth2-proxy}/bin/oauth2-proxy");
      secure = if svcConfig.tls.enable then "true" else "false";

      configFile = "${svc.configDir}/${name}.conf";
      configFileEtc = nixpkgs.lib.strings.removePrefix "/etc/" configFile;

      cookieSecretFile = "/run/${serviceName}/cookie-secret";
    in
    {
      config = (
        nixpkgs.lib.mkMerge [
          svc.config
          {
            environment.etc.${configFileEtc} = {
              text = ''
                http_address = "127.0.0.1:4180"
                reverse_proxy = true
                provider = "oidc"
                provider_display_name = "FoxDen"
                code_challenge_method = "S256"
                email_domains = ["*"]
                scope = "openid email profile"
                cookie_name = "_oauth2_proxy"
                cookie_expire = "168h"
                cookie_httponly = true
                cookie_secure = ${secure}
                skip_provider_button = true
                set_xauthrequest = true

                client_id = "${svcConfig.oAuth.clientId}"
                client_secret = "PKCE"
                cookie_secret_file = "${cookieSecretFile}"
                oidc_issuer_url = "https://auth.foxden.network/oauth2/openid/${svcConfig.oAuth.clientId}"
              '';
              user = "root";
              group = "root";
              mode = "0600";
            };

            foxDen.services.kanidm.oauth2.${svcConfig.oAuth.clientId} = mkOauthConfig inputs;

            systemd.services.${serviceName} = {
              restartTriggers = [ config.environment.etc.${configFileEtc}.text ];
              serviceConfig = {
                DynamicUser = true;
                ExecStartPre = [
                  (pkgs.writeShellScript "generate-cookie-secret" ''
                    if [ ! -f ${cookieSecretFile} ]; then
                      ${pkgs.coreutils}/bin/dd if=/dev/urandom bs=16 count=1 | ${pkgs.coreutils}/bin/base64 -w 0 > ${cookieSecretFile}
                    fi
                    ${pkgs.coreutils}/bin/chmod 600 ${cookieSecretFile}
                  '')
                ];
                RuntimeDirectory = serviceName;
                RuntimeDirectoryMode = "0700";
                LoadCredential = "oauth2-proxy.conf:${configFile}";
                ExecStart = "${cmd} --config=\"\${CREDENTIALS_DIRECTORY}/oauth2-proxy.conf\"";
              };
              wantedBy = [ "multi-user.target" ];
            };
          }
        ]
      );
    }
  );

  mkNginxHandler = (
    pkgs: handler: svcConfig:
    let
      bypassNetworks =
        (svcConfig.oAuth.bypassNetworks)
        ++ (
          if svcConfig.oAuth.bypassTrusted then
            [
              "10.1.0.0/16"
              "10.2.0.0/16"
              "fd2c:f4cb:63be:1::/64"
              "fd2c:f4cb:63be:2::/64"
            ]
          else
            [ ]
        );
    in
    if (svcConfig.oAuth.enable && (!svcConfig.oAuth.overrideService)) then
      ''
        location /oauth2/ {
          proxy_pass http://127.0.0.1:4180;
          proxy_set_header Host $host;
          proxy_set_header X-Real-IP $remote_addr;
          proxy_set_header X-Auth-Request-Redirect $request_uri;
        }
        location = /oauth2/auth {
          proxy_pass http://127.0.0.1:4180;
          proxy_set_header Host $host;
          proxy_set_header X-Real-IP $remote_addr;
          proxy_set_header X-Forwarded-Uri $request_uri;
          # nginx auth_request includes headers but not body
          proxy_set_header Content-Length "";
          proxy_pass_request_body off;
        }

        location / {
          ${
            if builtins.length bypassNetworks > 0 then
              ''
                satisfy any;
                allow ${builtins.concatStringsSep ";\nallow " bypassNetworks};
                deny all;
              ''
            else
              ""
          }
          auth_request /oauth2/auth;
          ${pkgs.foxden-http-errors.passthru.nginxErrorPages (
            nixpkgs.lib.filter (code: code != "401") (
              nixpkgs.lib.attrNames pkgs.foxden-http-errors.passthru.httpStateMap
            )
          )}
          error_page 401 =307 /oauth2/sign_in;

          auth_request_set $user $upstream_http_x_auth_request_user;
          auth_request_set $email $upstream_http_x_auth_request_email;
          auth_request_set $preferred_username $upstream_http_x_auth_request_preferred_username;
          proxy_set_header X-User $user;
          proxy_set_header X-Email $email;
          proxy_set_header X-Preferred-Username $preferred_username;
          ${handler}
        }
      ''
    else
      ''
        location / {
          ${handler}
        }
      ''
  );

  botPolicyPresets = {
    DEFAULT = null;
    CHALLENGE_EVERYONE = {
      bots = [
        {
          name = "catch-all-challenge";
          path_regex = ".*";
          action = "CHALLENGE";
        }
      ];
    };
  };

  nginxAcmeAlg = "ecdsa:256";

  mkNginxAcmeModule =
    pkgs:
    let
      gitSrc = pkgs.fetchFromGitHub {
        name = "acme";
        owner = "nginx";
        repo = "nginx-acme";
        rev = "v0.4.1";
        hash = "sha256-+Nvjij/2g0AM97mhYYjkbfhhuxdFS61hx+JwtV+IwIY=";
      };
      src =
        pkgs.runCommand "vendored-repo"
          {
            nativeBuildInputs = [
              pkgs.rustPlatform.cargoSetupHook
            ];
            cargoDeps = pkgs.rustPlatform.importCargoLock {
              lockFile = "${gitSrc}/Cargo.lock";
            };
          }
          ''
            mkdir -p $out
            cp -r ${gitSrc}/* $out/

            runHook postUnpack
            cp -r cargo-vendor-dir $out/
            cp -r .cargo $out/
          '';
    in
    pkgs.mkNginxPlugin {
      inherit src;
      pname = "acme";
      version = "0.4.1";

      preConfigure = ''
        export NGX_RUSTC_OPT="--config ${src}/.cargo/config.toml"
        export OPENSSL_NO_VENDOR=1
      '';

      nativeBuildInputs = with pkgs; [
        cargo
        rustPlatform.bindgenHook
        rustc
        pkg-config
      ];

      buildInputs = with pkgs; [
        openssl
      ];

      meta = with nixpkgs.lib; {
        description = "An NGINX module with the implementation of the automatic certificate management (ACMEv2) protocol";
        homepage = "https://github.com/nginx/nginx-acme";
        license = with licenses; [ asl20 ];
        maintainers = with maintainers; [ nyanloutre ];
      };
    };
in
{
  nixosModule =
    { config, pkgs, ... }:
    {
      options.foxDen.services.trustedProxies =
        with nixpkgs.lib.types;
        nixpkgs.lib.mkOption {
          type = listOf foxDenLib.types.ip;
          default = [ ];
        };

      options.foxDen.services.tlsHardwareAcceleration = nixpkgs.lib.mkEnableOption "Enable TLS hardware acceleration";

      config.foxDen.services.trustedProxies = [
        # foxIngress on the UniFi console (landevices/udm-apps.nix). Without it every
        # public client looks like 10.2.2.1 and passes the 10.0.0.0/8 bypasses.
        "10.2.2.1/32"
        "fd2c:f4cb:63be:2::a02:201/128"
      ];

      config.lib.foxDen.http.getCertFiles =
        svcConfig:
        let
          host = foxDenLib.hosts.getByName config svcConfig.host;
          hostNames = nixpkgs.lib.lists.uniqueStrings (
            nixpkgs.lib.flatten (map (iface: iface.dns.fqdns) (nixpkgs.lib.attrsets.attrValues host.interfaces))
          );
          # TODO: https://github.com/nginx/nginx-acme/issues/145
          baseName = nixpkgs.lib.trim (
            config.lib.foxDen.getStdout "${pkgs.nginx-acme-cache-key}/bin/nginx-acme-cache-key --key ${nginxAcmeAlg} ${nixpkgs.lib.concatStringsSep " " hostNames}"
          );
        in
        {
          cert = "${baseName}.crt";
          key = "${baseName}.key";
        };
    };

  inherit mkOauthConfig mkNginxHandler;

  mkOptions = (
    inputs:
    with nixpkgs.lib.types;
    {
      tls = {
        enable = nixpkgs.lib.mkEnableOption "Enable TLS for the service";
        hsts = nixpkgs.lib.mkOption {
          type = enum [
            false
            "preload"
            "limited"
          ];
          default = "limited";
          description = "Enable HSTS header for TLS connections";
        };
        preferPerformance = nixpkgs.lib.mkEnableOption "Prefer TLS performance over the highest possible security";
      };
      customReadyz = nixpkgs.lib.mkEnableOption "Don't handle /readyz endpoint for custom health checks";
      quic = nixpkgs.lib.mkEnableOption "Enable QUIC (HTTP/3) support";
      anubis = {
        enable = nixpkgs.lib.mkEnableOption "Enable Anubis integration for bot protection";
        routes = nixpkgs.lib.mkOption {
          type = listOf str;
          description = "List of route prefixes to protect with Anubis";
          default = [ ];
        };
        botPolicy = nixpkgs.lib.mkOption {
          type = enum (nixpkgs.lib.attrNames botPolicyPresets);
          default = "DEFAULT";
        };
        customBotPolicy = nixpkgs.lib.mkOption {
          type = nullOr (submodule {
            options = {
              bots = nixpkgs.lib.mkOption {
                type = listOf (submodule {
                  options = {
                    name = nixpkgs.lib.mkOption {
                      type = str;
                    };
                    path_regex = nixpkgs.lib.mkOption {
                      type = str;
                    };
                    action = nixpkgs.lib.mkOption {
                      type = enum [
                        "ALLOW"
                        "BLOCK"
                        "CHALLENGE"
                      ];
                    };
                    challenge = {
                      difficulty = nixpkgs.lib.mkOption {
                        type = nullOr int;
                        default = null;
                      };
                      algorithm = nixpkgs.lib.mkOption {
                        type = nullOr (enum [
                          "slow"
                          "fast"
                          "preact"
                          "metarefresh"
                        ]);
                        default = null;
                      };
                    };
                  };
                });
              };
            };
          });
          default = null;
        };
        extraBots = nixpkgs.lib.mkOption {
          type = listOf attrs;
          description = "Bot rules evaluated after Anubis' default ones";
          default = [ ];
        };
        thresholds = nixpkgs.lib.mkOption {
          type = nullOr (listOf attrs);
          description = "Replaces Anubis' weight thresholds (and their challenge difficulties), keeping its default bot rules";
          default = null;
        };
        default = nixpkgs.lib.mkEnableOption "Enable Anubis by default on all routes";
        bypassRoutes = nixpkgs.lib.mkOption {
          type = listOf str;
          description = "List of route prefixes that skip Anubis when it is enabled by default";
          default = [ ];
        };
        bypassNetworks = nixpkgs.lib.mkOption {
          type = listOf foxDenLib.types.ip;
          description = "Client networks that skip Anubis on every route";
          default = [
            "10.0.0.0/8"
            "fd2c:f4cb:63be::/48"
          ];
        };
      };
      oAuth = {
        enable = nixpkgs.lib.mkEnableOption "OAuth2 support";
        bypassTrusted = nixpkgs.lib.mkEnableOption "Bypass OAuth for trusted VLAN requests";
        bypassNetworks = nixpkgs.lib.mkOption {
          type = listOf foxDenLib.types.ip;
          default = [ ];
          description = "List of manual networks to bypass OAuth2";
        };
        overrideService = nixpkgs.lib.mkEnableOption "Don't setup OAuth2 Proxy service, the service has special handling";
        clientId = nixpkgs.lib.mkOption {
          type = str;
        };
        displayName = nixpkgs.lib.mkOption {
          type = str;
        };
        imageFile = nixpkgs.lib.mkOption {
          type = nullOr (either path str);
          default = null;
        };
      };
    }
    // (services.mkOptions inputs)
  );

  make = (
    inputs@{
      config,
      svcConfig,
      pkgs,
      dynamicUser ? true,
      http2 ? true,
      # SAMEORIGIN for apps that frame their own pages (Home Assistant's ingress panels)
      frameOptions ? "DENY",
      modules ? [ ],
      rawConfig ? null,
      ...
    }:
    let
      name = inputs.name;

      sslHwConfig =
        if config.foxDen.services.tlsHardwareAcceleration then
          ''
            ssl_protocols TLSv1.2;
            ssl_ciphers ECDHE-RSA-AES128-GCM-SHA256:ECDHE-ECDSA-AES128-GCM-SHA256:AES128-GCM-SHA256:ECDHE-ECDSA-AES256-GCM-SHA384:ECDHE-RSA-AES256-GCM-SHA384:AES256-GCM-SHA384;
            ssl_prefer_server_ciphers on;
          ''
        else
          "";

      sslBaseConfig =
        if svcConfig.tls.preferPerformance then
          ''
            ssl_conf_command Options KTLS,KTLSTxZerocopySendfile;
            ${sslHwConfig}
          ''
        else
          ''
            ssl_conf_command Options KTLS;
          '';

      package =
        (pkgs.nginx.override {
          modules = nixpkgs.lib.lists.unique (
            [
              (mkNginxAcmeModule pkgs)
            ]
            ++ modules
          );
        }).overrideAttrs
          (prev: {
            # nixpkgs no longer pulls in libxcrypt, so auth_basic would 500 on any crypt() hash ($2y$, $6$, ...)
            buildInputs = prev.buildInputs ++ [ pkgs.libxcrypt ];
          });

      storageRoot = "/var/lib/foxden/${name}";

      host = foxDenLib.hosts.getByName config svcConfig.host;

      hostMatchers = nixpkgs.lib.lists.uniqueStrings (
        nixpkgs.lib.flatten (map (iface: iface.dns.fqdns) (nixpkgs.lib.attrsets.attrValues host.interfaces))
      );

      svc = services.mkNamed name inputs;
      confFilePath = "${svc.configDir}/nginx.conf";
      confFileEtc = nixpkgs.lib.strings.removePrefix "/etc/" confFilePath;

      readyzConf =
        enabled:
        if enabled then
          ''
            location = /readyz {
              add_header Content-Type text/plain always;
              return 200 "OK";
            }
          ''
        else
          ''
            # Normal /readyz handling disabled
          '';

      # $foxden_anubis_upstream skips Anubis for bypassNetworks, see anubisNormalConfig
      anubisConfig = ''
        proxy_pass http://$foxden_anubis_upstream;

        proxy_http_version 1.1;
        proxy_request_buffering off;
        proxy_buffering off;
        client_max_body_size 0;

        proxy_set_header X-Real-Ip $remote_addr;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header Host $host;
        proxy_set_header X-Http-Version $server_protocol;
      '';

      securityHeaderConfig = ''
        add_header X-Content-Type-Options "nosniff" always;
        add_header X-Frame-Options "${frameOptions}" always;
      ''
      + (
        if svcConfig.tls.enable then
          if svcConfig.tls.hsts == "preload" then
            ''
              add_header Strict-Transport-Security "max-age=31536000; preload; includeSubDomains" always;
            ''
          else if svcConfig.tls.hsts == "limited" then
            ''
              add_header Strict-Transport-Security "max-age=31536000" always;
            ''
          else
            ""
        else
          ""
      );

      # Defaults to no-cache unless upstream sent its own Cache-Control, see $foxden_cache_control
      headerConfig = ''
        ${securityHeaderConfig}
        add_header Cache-Control $foxden_cache_control always;
      '';

      configFuncData = {
        inherit
          anubisConfig
          baseWebConfig
          defaultTarget
          headerConfig
          securityHeaderConfig
          package
          proxyConfig
          proxyConfigNoHost
          ;
      };

      anubisListener = flags: if svcConfig.anubis.enable then "listen 127.0.0.1:9898 ${flags};" else "";

      anubisRoutes =
        if svcConfig.anubis.enable then (svcConfig.anubis.routes ++ [ "/.within.website/" ]) else [ ];

      proxyConfigNoHost = ''
        proxy_http_version 1.1;
        proxy_request_buffering off;
        proxy_cache off;
        proxy_buffering off;
        fastcgi_request_buffering off;
        fastcgi_buffering off;
        client_max_body_size 0;
        chunked_transfer_encoding on;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        include ${package}/conf/fastcgi_params;
      '';
      proxyConfig = ''
        ${proxyConfigNoHost}
        proxy_set_header Host $host;
      '';
      defaultTarget = ''
        ${proxyConfig}
        ${inputs.target}
      '';
      hostConfig = ''
        # Custom config can be injected here
        ${if inputs.extraConfig or "" != "" then inputs.extraConfig configFuncData else ""}
        # Auto generated config below
        ${mkNginxHandler pkgs defaultTarget svcConfig}
      '';

      baseHttpConfig = readyz: ''
        listen 80;
        listen [::]:80;
        listen 81;

        ${headerConfig}

        include ${pkgs.foxden-http-errors.passthru.nginxConf};

        ${readyzConf readyz}
      '';
      baseHttpsConfig = readyz: ''
        listen 443;
        listen [::]:443;
        ${
          if svcConfig.quic then
            ''
              listen 443 quic;
              listen [::]:443 quic;
            ''
          else
            ""
        }
        listen 444;
        http2 ${if http2 then "on" else "off"};

        acme_certificate letsencrypt key=${nginxAcmeAlg};
        ssl_certificate $acme_certificate;
        ssl_certificate_key $acme_certificate_key;
        ${sslBaseConfig}

        ${headerConfig}

        include ${pkgs.foxden-http-errors.passthru.nginxConf};

        ${readyzConf readyz}
      '';
      useStockReadyz = !svcConfig.customReadyz;
      baseWebConfig =
        if svcConfig.tls.enable then baseHttpsConfig useStockReadyz else baseHttpConfig useStockReadyz;

      anubisNormalConfig =
        if svcConfig.anubis.enable then
          ''
            # Internal clients (runners pushing large blobs, etc.) go straight to the inner server
            geo $foxden_anubis_upstream {
              default 127.0.0.1:9899;
              ${nixpkgs.lib.concatMapStringsSep "\n  " (
                net: "${net} 127.0.0.1:9898;"
              ) svcConfig.anubis.bypassNetworks}
            }

            # 1 for the same internal clients, usable by extraConfig in the inner server (after realip)
            geo $foxden_anubis_bypass {
              default 0;
              ${nixpkgs.lib.concatMapStringsSep "\n  " (net: "${net} 1;") svcConfig.anubis.bypassNetworks}
            }

            server {
              server_name ${builtins.concatStringsSep " " hostMatchers};
              ${anubisListener ""}
              include ${pkgs.foxden-http-errors.passthru.nginxConf};
              set_real_ip_from 127.0.0.0/8;
              real_ip_header X-Real-IP;
              ${hostConfig}
            }
          ''
        else
          "";

      normalConfig =
        if svcConfig.anubis.default && svcConfig.anubis.enable then
          ''
            server {
              server_name ${builtins.concatStringsSep " " hostMatchers};
              ${baseWebConfig}
              location / {
                ${anubisConfig}
              }
              ${nixpkgs.lib.concatStringsSep "\n" (
                map (route: ''
                  location ${route} {
                    ${proxyConfig}
                    proxy_pass http://127.0.0.1:9898;
                  }
                '') svcConfig.anubis.bypassRoutes
              )}
            }
            ${anubisNormalConfig}
          ''
        else
          ''
            server {
              server_name ${builtins.concatStringsSep " " hostMatchers};
              ${baseWebConfig}
              ${nixpkgs.lib.concatStringsSep "\n" (
                map (route: ''
                  location ${route} {
                    ${anubisConfig}
                  }
                '') anubisRoutes
              )}
              ${hostConfig}
            }
            ${anubisNormalConfig}
          '';
    in
    {
      config = (
        nixpkgs.lib.mkMerge [
          svc.config
          (nixpkgs.lib.mkIf (
            svcConfig.oAuth.enable && (!svcConfig.oAuth.overrideService)
          ) (mkOauthProxy inputs).config)
          (nixpkgs.lib.mkIf svcConfig.anubis.enable (services.mkNamed "anubis-${name}" inputs).config)
          {
            environment.etc.${confFileEtc} = {
              text = ''
                ${nixpkgs.lib.optionalString (
                  package.dynamicModules != [ ]
                ) "include ${package}/etc/nginx/dynamic-modules.conf;"}
                worker_processes auto;
                worker_cpu_affinity auto;
                worker_rlimit_nofile 100000;

                error_log stderr notice;
                pid /tmp/nginx.pid;

                events {
                  worker_connections 4096;
                  use epoll;
                  multi_accept on;
                  accept_mutex off;
                }

                ${(inputs.extraMainConfig or (data: "")) configFuncData}

                http {
                  access_log off;
                  log_not_found off;

                  etag off;
                  if_modified_since off;

                  include ${package}/conf/mime.types;
                  default_type application/octet-stream;

                  keepalive_timeout 30;
                  keepalive_requests 1000;
                  keepalive_time 1h;

                  client_body_timeout 12s;
                  client_header_timeout 12s;
                  send_timeout 10s;
                  # Subrequests (auth_request, error_page) check the body size against
                  # their own location, so a per-location 0 still 413s large uploads
                  client_max_body_size 0;

                  sendfile on;
                  sendfile_max_chunk 1m;
                  tcp_nopush on;
                  tcp_nodelay on;

                  map $http_upgrade $connection_upgrade {
                    default upgrade;
                    "" "";
                  }

                  # Without Cache-Control, browsers heuristically cache based on Last-Modified (1970 in the Nix store)
                  map $upstream_http_cache_control $foxden_cache_control {
                    default "";
                    "" "no-cache";
                  }

                  acme_shared_zone zone=ngx_acme_shared:64k;
                  acme_issuer letsencrypt {
                    uri https://acme-v02.api.letsencrypt.org/directory;
                    contact ssl@foxden.network;
                    state_path ${storageRoot}/acme;
                    accept_terms_of_service;
                  }

                  resolver ${nixpkgs.lib.strings.concatStringsSep " " (map foxDenLib.util.bracketIPv6 host.nameservers)};

                  ${foxDenLib.nginx.mkProxiesText "  " config}

                  ${(inputs.extraHttpConfig or (data: "")) configFuncData}

                  ${
                    if builtins.elem pkgs.nginxModules.njs modules then
                      ''
                        js_path "/njs/lib/";
                        js_fetch_trusted_certificate /etc/ssl/certs/ca-certificates.crt;
                      ''
                    else
                      ""
                  }

                  server {
                    server_name _;
                    listen 80 default_server;
                    listen [::]:80 default_server;
                    listen 81 default_server proxy_protocol;
                    ${anubisListener "default_server"}

                    include ${pkgs.foxden-http-errors.passthru.nginxConf};
                    return 404;
                  }

                  ${
                    if svcConfig.tls.enable then
                      ''
                        server {
                          server_name _;
                          listen 443 ssl default_server;
                          listen [::]:443 ssl default_server;
                          ${
                            if svcConfig.quic then
                              ''
                                listen 443 quic reuseport;
                                listen [::]:443 quic reuseport;
                              ''
                            else
                              ""
                          }
                          listen 444 ssl default_server proxy_protocol;
                          http2 ${if http2 then "on" else "off"};

                          include ${pkgs.foxden-http-errors.passthru.nginxConf};
                          ssl_reject_handshake on;
                          return 404;
                        }

                        server {
                          server_name ${builtins.concatStringsSep " " hostMatchers};
                          ${baseHttpConfig true}

                          location / {
                            return 301 https://$http_host$request_uri;
                          }
                        }
                      ''
                    else
                      ""
                  }

                ${if rawConfig != null then rawConfig configFuncData else normalConfig}
                }
              '';
              mode = "0600";
            };

            foxDen.hosts.hosts.${svcConfig.host}.webservice = {
              enable = true;
              quicPort = if svcConfig.quic then 443 else 0;
            };

            services.anubis.instances.${name} = nixpkgs.lib.mkIf svcConfig.anubis.enable {
              enable = true;
              user = "anubis-${name}";
              group = config.systemd.services.${name}.serviceConfig.Group or "anubis-${name}";
              extraFlags = [ "--xff-strip-private=false" ];
              settings = {
                BIND = "127.0.0.1:9899";
                BIND_NETWORK = "tcp";
                METRICS_BIND = "/run/anubis/anubis-${name}/anubis-metrics.sock";
                METRIC_BIND_NETWORK = "unix";
                TARGET = "http://127.0.0.1:9898";
                COOKIE_SECURE = if svcConfig.tls.enable then "true" else "false";
                WEBMASTER_EMAIL = "webmaster@foxden.network";
                REDIRECT_DOMAINS = builtins.concatStringsSep "," hostMatchers;
              };
              policy.extraBots = svcConfig.anubis.extraBots;
              policy.settings =
                let
                  botPolicy =
                    if svcConfig.anubis.customBotPolicy != null then
                      svcConfig.anubis.customBotPolicy
                    else
                      botPolicyPresets.${svcConfig.anubis.botPolicy};
                in
                # null keeps Anubis' built-in default policy
                nixpkgs.lib.mkMerge [
                  (nixpkgs.lib.mkIf (botPolicy != null) botPolicy)
                  (nixpkgs.lib.mkIf (svcConfig.anubis.thresholds != null) {
                    inherit (svcConfig.anubis) thresholds;
                  })
                ];
            };

            systemd.services."anubis-${name}" = nixpkgs.lib.mkIf svcConfig.anubis.enable {
              serviceConfig =
                let
                  stockSvc = config.systemd.services."anubis-${name}";
                  policyFile = stockSvc.environment.POLICY_FNAME or null;
                in
                {
                  BindReadOnlyPaths = nixpkgs.lib.mkIf (policyFile != null) [ policyFile ];
                };
            };

            systemd.services.${name} = {
              after = nixpkgs.lib.mkIf svcConfig.anubis.enable [ "anubis-${name}.service" ];
              wants = nixpkgs.lib.mkIf svcConfig.anubis.enable [ "anubis-${name}.service" ];

              restartTriggers = [ config.environment.etc.${confFileEtc}.text ];
              serviceConfig = {
                DynamicUser = dynamicUser;
                StateDirectory = nixpkgs.lib.strings.removePrefix "/var/lib/" storageRoot;
                LoadCredential = "nginx.conf:${confFilePath}";
                ExecStartPre = [
                  "${pkgs.coreutils}/bin/mkdir -p ${storageRoot}/acme"
                ];
                BindPaths = if dynamicUser then [ ] else [ storageRoot ];
                BindReadOnlyPaths = [
                  pkgs.foxden-http-errors.passthru.nginxConf
                  pkgs.foxden-http-errors
                ];
                ExecStart = "${package}/bin/nginx -g 'daemon off;' -e stderr -c \"\${CREDENTIALS_DIRECTORY}/nginx.conf\"";
              };
              wantedBy = [ "multi-user.target" ];
            };
          }
        ]
      );
    }
  );
}
