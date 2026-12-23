# Home Assistant and what used to be its add-ons, all in its host's netns
# (iot, with the devices it controls: discovery and Matter need the same link):
#
# - Home Assistant itself, its YAML from homeassistant/ in this repo: copied
#   (writable, so the UI can be used to try changes) into /var/lib/hass on
#   every start, which puts back what's in the repo. The sidebar panels are
#   /etc/home-assistant/foxden.yaml, which configuration.yaml includes as a
#   package.
# - nginx in front (foxIngress and the LAN talk to it), with HA's own OIDC
#   login (auth_oidc), so no oauth2-proxy.
# - ESPHome Device Builder, Z-Wave JS UI, Matter Server (matter.js), Vacuula
#   and a code-server on /var/lib/hass, each only on loopback, shown in HA's
#   sidebar by hass_ingress (behind HA's login, admins only) like the add-ons'
#   ingress panels were.
# - Mosquitto, for HA and the devices that publish to it.
#
# The add-on services that keep state stay down until it has been restored
# (Condition*): an un-onboarded HA would let anyone onboard it, and a fresh
# Z-Wave JS or Matter server would start a network of its own (and a fresh
# Vacuula a certificate of its own).
{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;
  svcConfig = config.foxDen.services.homeassistant;

  configDir = config.services.home-assistant.configDir;
  hostName = services.getFirstFQDN config svcConfig;

  ports = {
    hass = 8123;
    esphome = 6052;
    esphomeRemoteBuild = 6055;
    zwave = 8091;
    zwaveServer = 3000;
    matter = 5580;
    vacuula = 8050;
    code = 8443;
  };

  # Joins the host's netns. Not services.make: these keep their nixpkgs
  # hardening (two of them chroot themselves), and HA needs USB devices and
  # BlueZ's D-Bus, which its confinement would hide
  inHost =
    let
      host = foxDenLib.hosts.getByName config svcConfig.host;
    in
    {
      requires = [ host.unit ];
      bindsTo = [ host.unit ];
      after = [ host.unit ];
      serviceConfig = {
        NetworkNamespacePath = host.namespacePath;
        BindReadOnlyPaths = [ "${host.resolvConf}:/etc/resolv.conf" ];
      };
    };

  # Vacuula's package (nix/packages/vacuula) is where Renovate bumps it
  vacuulaData = "/var/lib/vacuula";

  ingressPath = name: "/api/ingress/${name}";

  # homeassistant/ at the repo's root: HA's part, and ESPHome's (esphome/),
  # which each service copies over on start
  repoConfig = ../../../../homeassistant;
  hassConfig = lib.fileset.toSource {
    root = repoConfig;
    fileset = lib.fileset.difference repoConfig (
      lib.fileset.unions [
        (repoConfig + "/esphome")
        (repoConfig + "/AGENTS.md")
        (repoConfig + "/CLAUDE.md")
      ]
    );
  };
  # Plus the firmware the nixie clock's ESPHome node flashes into its
  # ATmega (custom-clock-nixie-dori.yaml), built from nixieclock/, and the
  # linescope component's page script, type-checked and built from its
  # TypeScript (its __init__.py inlines scope.js into scope.html)
  esphomeConfig =
    pkgs.runCommand "esphome-config"
      {
        nativeBuildInputs = [
          pkgs.esbuild
          pkgs.typescript
        ];
      }
      ''
        cp -r ${repoConfig + "/esphome"} $out
        chmod -R u+w $out
        install -Dm444 ${pkgs.nixieclock}/nixieclock.hex $out/firmware/nixieclock.hex
        linescope=$out/components/linescope
        tsc -p $linescope
        esbuild $linescope/scope.ts --format=iife --target=es2020 --minify \
          --log-level=warning --outfile=$linescope/scope.js
      '';

  # Copies src over dst as plain writable files (UI edits work until the next
  # start) and deletes what an earlier copy put there but src no longer has.
  # Everything else in dst (.storage, secrets.yaml, ...) is left alone.
  mkConfigSync =
    name: src: dst:
    pkgs.writeShellScript "${name}-config-sync" ''
      set -eu
      manifest=${dst}/.foxden-config-files
      files=$(cd ${src} && find . -type f | sort)
      if [ -e "$manifest" ]; then
        comm -23 "$manifest" - <<<"$files" | while IFS= read -r f; do
          rm -f -- "${dst}/$f"
        done
      fi
      mkdir -p ${dst}
      cp -rT --no-preserve=mode,ownership,timestamps ${src} ${dst}
      # Without the store's modes, but scripts/ has to stay executable
      (cd ${src} && find . -type f -perm -u+x -exec chmod +x -- ${dst}/{} \;)
      printf '%s\n' "$files" > "$manifest"
    '';
  hassConfigSync = mkConfigSync "hass" hassConfig configDir;
  esphomeConfigSync = mkConfigSync "esphome" esphomeConfig "${configDir}/esphome";

  # HA keeps its http settings in .storage/http and imports the YAML only
  # once (the store from the VM trusted the add-on network), so they're
  # written into the store before every start instead. Only nginx talks to
  # it (the HAOS VM had 8123 open on iot, too).
  httpSettings = {
    server_host = [
      "127.0.0.1"
      "::1"
    ];
    server_port = 8123;
    use_x_forwarded_for = true;
    trusted_proxies = [
      "127.0.0.1/32"
      "::1/128"
    ];
  };

  # What HA stores as its default config, for a store that doesn't exist yet
  httpStoreDefault = {
    version = 3;
    minor_version = 2;
    key = "http";
    data = {
      stable = {
        ssl_peer_certificate_remote = false;
        cors_allowed_origins = [ "https://cast.home-assistant.io" ];
        login_attempts_threshold = -1;
        ip_ban_enabled = true;
        ssl_profile = "modern";
        use_x_frame_options = true;
        created_at = "1970-01-01T00:00:00+00:00";
        error = null;
        error_message = null;
      };
      pending = null;
      yaml_migration_done = true;
    };
  };

  storageScript = pkgs.writeShellScript "hass-storage" ''
    set -eu
    store=${configDir}/.storage/http
    if [ -e "$store" ]; then
      base=$(cat "$store")
    else
      base=${lib.escapeShellArg (builtins.toJSON httpStoreDefault)}
    fi
    # pending: an unconfirmed change from the UI would win over stable
    printf '%s' "$base" | ${lib.getExe pkgs.jq} \
      --argjson http ${lib.escapeShellArg (builtins.toJSON httpSettings)} \
      '.data.stable += $http | .data.pending = null | .data.yaml_migration_done = true' \
      > "$store.foxden"
    mv "$store.foxden" "$store"

    # The ESPHome integration's dashboard (device builder: updates, keys
    # for reauth), which only the supervisor's discovery ever set
    store=${configDir}/.storage/esphome.dashboard
    if [ -e "$store" ]; then
      base=$(cat "$store")
    else
      base='{"version":1,"minor_version":1,"key":"esphome.dashboard","data":{}}'
    fi
    printf '%s' "$base" | ${lib.getExe pkgs.jq} \
      --argjson port ${toString ports.esphome} \
      '.data.info = {addon_slug: (.data.info.addon_slug // "esphome"), host: "127.0.0.1", port: $port}' \
      > "$store.foxden"
    mv "$store.foxden" "$store"

    # The marketplace (formerly HACS) still has the integrations it installed
    # on the HAOS VM on record, at the versions they had there. Nix installs
    # them now, so it offers updates that are in already, and installing one
    # would replace the symlink into the store. It won't uninstall what has
    # config entries, but at startup it forgets installs whose folder
    # (custom_components/<domain>) is gone, with their update entities. So
    # send it looking for one that never exists.
    store=${configDir}/.storage/marketplace.repositories
    if [ -e "$store" ]; then
      ${lib.getExe pkgs.jq} \
        --argjson domains ${lib.escapeShellArg (builtins.toJSON nixDomains)} \
        '.data |= map_values(
          if .installed == true and .category == "integration"
            and (.domain | IN($domains[]))
          then .domain += "-managed-by-nix" else . end)' \
        "$store" > "$store.foxden"
      mv "$store.foxden" "$store"
    fi
  '';

  # The custom integrations nix links into custom_components/
  nixDomains = map (c: c.domain) config.services.home-assistant.customComponents;

  foxdenPackage = (pkgs.formats.yaml { }).generate "foxden.yaml" {
    # hass_ingress: proxied through HA under /api/ingress/<name>, which it
    # sends as X-Ingress-Path (what the add-ons get from the supervisor)
    ingress = {
      esphome = {
        title = "ESPHome";
        icon = "mdi:chip";
        url = "http://127.0.0.1:${toString ports.esphome}";
        require_admin = true;
      };
      zwave_js_ui = {
        title = "Z-Wave JS";
        icon = "mdi:z-wave";
        url = "http://127.0.0.1:${toString ports.zwave}";
        require_admin = true;
        # Its base path (the add-on's nginx sets it from X-Ingress-Path)
        headers.x-external-path = ingressPath "zwave_js_ui";
      };
      matter_server = {
        title = "Matter Server";
        icon = "mdi:hubspot";
        url = "http://127.0.0.1:${toString ports.matter}";
        require_admin = true;
      };
      vacuula = {
        title = "Vacuula";
        icon = "mdi:robot-vacuum-variant";
        url = "http://127.0.0.1:${toString ports.vacuula}";
        # The web app only knows the supervisor's ingress path
        # (/^\/api\/hassio_ingress\/[^/]+/ in app/src/http.ts) and otherwise
        # calls /api at the root, which is HA's
        rewrite = [
          {
            mode = "body";
            name = ".*javascript";
            match = ''hassio_ingress\\/\[\^/\]\+'';
            replace = ''ingress\\/vacuula'';
          }
        ];
      };
      code = {
        title = "Studio Code Server";
        icon = "mdi:microsoft-visual-studio-code";
        url = "http://127.0.0.1:${toString ports.code}";
        require_admin = true;
      };
    };
  };

  # For scripts/linescope-report.py (the HA container shipped these)
  linescopePython = pkgs.python3.withPackages (ps: [
    ps.numpy
    ps.pillow
  ]);
in
{
  options.foxDen.services.homeassistant = services.http.mkOptions { name = "Home Assistant"; } // {
    zwaveSerialPort = lib.mkOption {
      type = lib.types.str;
      description = "The Z-Wave controller, as Z-Wave JS UI's settings name it";
    };
    devices = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Further device nodes (or classes, like char-usb_device) HA may open";
    };
    mqttUsers = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ "homeassistant" ];
      description = "Mosquitto users, each with its password in the sops secret homeassistant-mqtt-<user>";
    };
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.http.make {
        inherit svcConfig pkgs config;
        name = "http-homeassistant";
        # hass_ingress shows the add-ons' UIs in same-origin frames
        frameOptions = "SAMEORIGIN";
        target = ''
          proxy_pass http://127.0.0.1:${toString ports.hass};
          # HA sends its own (SAMEORIGIN too); two would read as invalid
          proxy_hide_header X-Frame-Options;
          proxy_read_timeout 1h;
          proxy_send_timeout 1h;
        '';
      }).config
      {
        # Vacuula, the server the Neato robots were set up to reach on this IP
        # (ports 335 and 3443; its web app and API on 8050)
        systemd.services.vacuula = lib.mkMerge [
          inHost
          {
            description = "Vacuula";
            wantedBy = [ "multi-user.target" ];
            environment = {
              VACUULA_DATA_DIR = vacuulaData;
              GEN3_PORT = "335";
              GEN4_PORT = "3443";
              VACUULA_PORT = toString ports.vacuula;
              GEN3_ENABLED = "True";
              GEN4_ENABLED = "True";
              MDNS_ENABLED = "True";
            };
            # A fresh one would make a certificate the robots don't trust.
            # DynamicUser: /var/lib/vacuula is a link into /var/lib/private,
            # which is what's persisted.
            unitConfig.ConditionPathExists = "/var/lib/private/vacuula/vacuula.db";
            serviceConfig = {
              ExecStartPre = lib.getExe' pkgs.vacuula "vacuula-migrate";
              ExecStart = lib.getExe pkgs.vacuula;
              Restart = "always";
              RestartSec = "5s";
              DynamicUser = true;
              StateDirectory = "vacuula";
              StateDirectoryMode = "0700";
              AmbientCapabilities = [ "CAP_NET_BIND_SERVICE" ];
              CapabilityBoundingSet = [ "CAP_NET_BIND_SERVICE" ];
              ProtectHome = true;
              ProtectClock = true;
              ProtectKernelLogs = true;
              ProtectKernelModules = true;
              ProtectKernelTunables = true;
              ProtectControlGroups = true;
              ProtectHostname = true;
              PrivateDevices = true;
              RestrictAddressFamilies = [
                "AF_INET"
                "AF_INET6"
                "AF_UNIX"
                "AF_NETLINK"
              ];
              RestrictNamespaces = true;
              RestrictRealtime = true;
              LockPersonality = true;
              SystemCallArchitectures = "native";
            };
          }
        ];
      }
      {
        services.home-assistant = {
          enable = true;
          # configuration.yaml is homeassistant/'s (hassConfigSync)
          config = null;

          extraComponents = [
            # configuration.yaml
            "auth"
            "command_line"
            "default_config"
            "ffmpeg"
            "google_translate"
            "prometheus"
            "recorder"
            "shell_command"
            "template"
            "tts"
            # Config entries (Settings -> Devices & services). Every
            # integration needs its Python requirements built in, so a new
            # one has to be added here before it can be set up in the UI.
            "airnow"
            "analytics"
            "apple_tv"
            "backup"
            "bluetooth"
            "esphome"
            "go2rtc"
            "govee_light_local"
            "homekit"
            # Discovery only: HomeKit and Nanoleaf devices it finds
            "homekit_controller"
            "hue"
            "ibeacon"
            "ipp"
            "lg_thinq"
            "llama_cpp"
            "matter"
            "mcp"
            "met"
            "mobile_app"
            "mqtt"
            "nanoleaf"
            "nest"
            "playstation_network"
            "private_ble_device"
            "smartthings"
            "spotify"
            "sun"
            "switch_as_x"
            "switchbot"
            "telegram_bot"
            "tesla_wall_connector"
            "thread"
            "unifi"
            "upnp"
            "usb"
            "withings"
            "wyoming"
            "yamaha_musiccast"
            "zha"
            "zwave_js"
          ];

          customComponents =
            (with pkgs.home-assistant-custom-components; [
              auth_oidc
              blitzortung
              ingress
            ])
            ++ (with pkgs.foxden-hass-components; [
              bermuda
              cc1101duino
              ecoflow
              haghs
              hass_dyson
              localthings
              sndway_spl
              tesla_custom
              vacuula
            ]);
        };

        # HA's local adapter scans passively (as on HAOS), which on BlueZ needs
        # the experimental AdvertisementMonitor API
        hardware.bluetooth = {
          enable = true;
          settings.General.Experimental = true;
        };
        # The bluetooth module keeps bluetoothd running through a switch (for
        # desktops' connections), so a changed main.conf would never apply
        systemd.services.bluetooth = {
          restartIfChanged = lib.mkForce true;
          restartTriggers = [ config.environment.etc."bluetooth/main.conf".source ];
        };

        environment.etc."home-assistant/foxden.yaml".source = foxdenPackage;

        systemd.services.home-assistant = lib.mkMerge [
          inHost
          {
            restartTriggers = [
              foxdenPackage
              storageScript
              hassConfigSync
            ];
            preStart = lib.mkAfter ''
              ${hassConfigSync}
              ${storageScript}
            '';
            unitConfig.ConditionPathExists = "${configDir}/.storage/onboarding";

            # What configuration.yaml's shell_command / command_line and
            # scripts/ run (cwd is the config dir)
            path = [
              linescopePython
              pkgs.avrdude
              pkgs.curl
              pkgs.ffmpeg-headless
              pkgs.git
              pkgs.iputils
            ];

            serviceConfig = {
              DeviceAllow = [
                "char-ttyACM rw"
                "char-ttyUSB rw"
              ]
              ++ map (dev: "${dev} rw") svcConfig.devices;
              SupplementaryGroups = [ "dialout" ];
              # iputils' ping drops its capabilities first (the module only
              # allows that for the ping integration; command_line pings, too)
              # mkAfter: has to come after the module's ~@privileged
              SystemCallFilter = lib.mkAfter [
                "capset"
                "setuid"
              ];
            };
          }
        ];

        # ESPHome Device Builder on /var/lib/hass/esphome (homeassistant/esphome
        # here, copied on start), so as hass
        services.esphome.enable = true;
        systemd.services.esphome = lib.mkMerge [
          inHost
          {
            restartTriggers = [ esphomeConfigSync ];
            preStart = "${esphomeConfigSync}";
            serviceConfig = {
              User = lib.mkForce "hass";
              Group = lib.mkForce "hass";
              ExecStart = lib.mkForce (
                lib.escapeShellArgs [
                  (lib.getExe config.services.esphome.package)
                  "--host=127.0.0.1"
                  "--port=${toString ports.esphome}"
                  "--log-level=${config.services.esphome.logLevel}"
                  "--remote-build-host=127.0.0.1"
                  "--remote-build-port=${toString ports.esphomeRemoteBuild}"
                  # hass_ingress passes the browser's Origin through
                  "--trusted-domains=${hostName}"
                  "${configDir}/esphome"
                ]
              );
              ReadWritePaths = [ configDir ];
            };
          }
        ];

        services.zwave-js-ui = {
          enable = true;
          serialPort = svcConfig.zwaveSerialPort;
          settings = {
            HOST = "127.0.0.1";
            PORT = toString ports.zwave;
            # Overrides (and locks) these in its settings: the add-on's had the
            # Z-Wave JS server (no auth) on every address, which here is iot's
            ZWAVE_EXTERNAL_SETTINGS = builtins.toFile "zwave-js-ui-settings.json" (
              builtins.toJSON {
                serverEnabled = true;
                serverHost = "127.0.0.1";
                serverPort = ports.zwaveServer;
                serverServiceDiscoveryDisabled = true;
                # The add-on's was under /data
                deviceConfigPriorityDir = "/var/lib/zwave-js-ui/config";
              }
            );
          };
        };
        systemd.services.zwave-js-ui = lib.mkMerge [
          inHost
          {
            unitConfig.ConditionPathExists = "/var/lib/private/zwave-js-ui/settings.json";
            # The add-on's settings send to the supervisor's broker
            # (core-mosquitto); HA uses the Z-Wave JS server, not MQTT
            preStart = ''
              settings=/var/lib/zwave-js-ui/settings.json
              ${lib.getExe pkgs.jq} \
                'if .mqtt.host == "core-mosquitto" then .mqtt.disabled = true else . end' \
                "$settings" > "$settings.foxden"
              mv "$settings.foxden" "$settings"
            '';
          }
        ];

        services.matterjs-server = {
          enable = true;
          listenAddress = "127.0.0.1";
          port = ports.matter;
          # What the add-on ran it with: the fabric and vendor IDs have to
          # match its storage, or the devices aren't ours any more
          extraArgs = [
            "--primary-interface=${foxDenLib.hosts.getInterfaceName config svcConfig.host}"
            "--fabricid=2"
            "--vendorid=4939"
            "--enable-time-sync"
          ];
        };
        systemd.services.matterjs-server = lib.mkMerge [
          inHost
          {
            before = [ "home-assistant.service" ];
            unitConfig.ConditionDirectoryNotEmpty = "/var/lib/private/matterjs-server";
          }
        ];

        services.mosquitto = {
          enable = true;
          listeners = [
            {
              port = 1883;
              users = lib.genAttrs svcConfig.mqttUsers (user: {
                passwordFile =
                  config.lib.foxDen.sops.mkIfAvailable
                    config.sops.secrets."homeassistant-mqtt-${user}".path;
                acl = [ "readwrite #" ];
              });
            }
          ];
        };
        systemd.services.mosquitto = inHost;
        sops.secrets = lib.genAttrs (map (user: "homeassistant-mqtt-${user}") svcConfig.mqttUsers) (
          _: config.lib.foxDen.sops.mkIfAvailable { }
        );

        # Replaces the VS Code, File editor and Terminal add-ons (trying
        # changes on the box; they go into this repo through a PR)
        services.code-server = {
          enable = true;
          user = "hass";
          group = "hass";
          host = "127.0.0.1";
          port = ports.code;
          # Only reachable through hass_ingress, behind HA's login
          auth = "none";
          disableTelemetry = true;
          disableUpdateCheck = true;
          userDataDir = "/var/lib/hass-code-server/data";
          extensionsDir = "/var/lib/hass-code-server/extensions";
          extraPackages = with pkgs; [
            git
            openssh
          ];
          # Not the config dir, which is hass' home
          extraEnvironment.HOME = "/var/lib/hass-code-server";
          extraArguments = [ configDir ];
        };
        systemd.services.code-server = lib.mkMerge [
          inHost
          { serviceConfig.StateDirectory = "hass-code-server"; }
        ];

        environment.persistence."/nix/persist/homeassistant" = {
          hideMounts = true;
          directories = [
            {
              directory = configDir;
              user = "hass";
              group = "hass";
              mode = "0700";
            }
            {
              directory = "/var/lib/esphome";
              user = "hass";
              group = "hass";
              mode = "0750";
            }
            {
              directory = "/var/lib/hass-code-server";
              user = "hass";
              group = "hass";
              mode = "0700";
            }
            {
              directory = "/var/lib/mosquitto";
              user = "mosquitto";
              group = "mosquitto";
              mode = "0700";
            }
          ];
        };
      }
    ]
  );
}
