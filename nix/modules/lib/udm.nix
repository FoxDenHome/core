# Apps that run on the UniFi gateway itself (Dream Machine Pro Max), deployed
# by unifi/unifi.py (section apps). Each is a static arm64 binary run by the
# console's own systemd, in a network namespace of its own: a veth bridged
# into its VLAN gives it the address nix declares for it
# (systems/x86_64-linux/landevices/udm-apps.nix), so DNS, firewall policies and
# port forwards reach it like any other host on the LAN. The console's own
# addresses can't be used, UniFi OS listens on 80/443 there.
#
# The bundle (flake output udmApps) holds, per app, apps/<name>/ (binary,
# config, CA bundle) and units/foxden-<name>.service, plus netns.sh and
# manifest.json. unifi/unifisync/apps.py copies it to root on the console and
# installs the units.
{
  nixpkgs,
  foxIngress,
  foxMail,
  ...
}:
let
  lib = nixpkgs.lib;
  pkgs = nixpkgs.legacyPackages.x86_64-linux;

  # UniFi OS keeps /data across firmware updates (the root filesystem is reset)
  root = "/data/foxden";

  # Static arm64 builds: Go cross-compiles by itself, no cross toolchain needed
  arm64 =
    pkg: exe:
    let
      built = pkg.overrideAttrs (old: {
        env = (old.env or { }) // {
          GOOS = "linux";
          GOARCH = "arm64";
          CGO_ENABLED = "0";
        };
        doCheck = false;
      });
    in
    "${built}/bin/linux_arm64/${exe}";

  dashboardPkg = import ../../packages/foxden-dashboard/package.nix {
    inherit lib pkgs;
  };

  # Hardening every app gets. CAP_NET_BIND_SERVICE only where it listens below 1024.
  unitFor =
    {
      name,
      description,
      exe,
      environment ? { },
      envFile ? false,
      bindLow ? false,
      memoryMax,
    }:
    let
      app = "${root}/apps/${name}";
      env = {
        SSL_CERT_FILE = "${app}/cacert.pem";
      }
      // environment;
    in
    ''
      [Unit]
      Description=${description} (FoxDen, unifi/unifi.py apps)
      Requires=foxden-netns@${name}.service
      BindsTo=foxden-netns@${name}.service
      After=foxden-netns@${name}.service

      [Service]
      Type=simple
      ExecStart=${app}/bin/${exe}
      ${
        lib.concatStrings (lib.mapAttrsToList (k: v: "Environment=${k}=${v}\n") env)
      }${lib.optionalString envFile "EnvironmentFile=${root}/secrets/${name}.env\n"}NetworkNamespacePath=/run/netns/${name}
      # The console's resolv.conf points at 127.0.0.1, the namespace's own loopback
      BindReadOnlyPaths=${app}/resolv.conf:/etc/resolv.conf
      User=foxden-${name}
      Group=foxden-${name}
      ${
        if bindLow then
          "AmbientCapabilities=CAP_NET_BIND_SERVICE\nCapabilityBoundingSet=CAP_NET_BIND_SERVICE"
        else
          "CapabilityBoundingSet="
      }
      NoNewPrivileges=yes
      ProtectSystem=strict
      ProtectHome=yes
      PrivateTmp=yes
      PrivateDevices=yes
      ProtectKernelTunables=yes
      ProtectKernelModules=yes
      ProtectControlGroups=yes
      RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
      RestrictNamespaces=yes
      LockPersonality=yes
      ReadWritePaths=${root}/data/${name}
      WorkingDirectory=${root}/data/${name}
      MemoryMax=${memoryMax}
      Nice=10
      Restart=always
      RestartSec=15s

      [Install]
      WantedBy=multi-user.target
    '';

  # System users foxden-<name> with these ids, which apps.py creates on the
  # console (systemd won't run a numeric User= without a passwd entry)
  uids = {
    foxingress = 61001;
    foxmail = 61002;
    dashboard = 61003;
  };

  netnsUnit = ''
    [Unit]
    Description=FoxDen app network namespace %i (unifi/unifi.py apps)
    After=network-online.target
    Wants=network-online.target

    [Service]
    Type=oneshot
    RemainAfterExit=yes
    ExecStart=${root}/netns.sh up %i
    ExecStop=${root}/netns.sh down %i
  '';

  checkService = ''
    [Unit]
    Description=Keep FoxDen app veths in their bridges (unifi/unifi.py apps)

    [Service]
    Type=oneshot
    ExecStart=${root}/netns.sh check
  '';

  checkTimer = ''
    [Unit]
    Description=Keep FoxDen app veths in their bridges (unifi/unifi.py apps)

    [Timer]
    OnBootSec=1min
    OnUnitActiveSec=1min

    [Install]
    WantedBy=timers.target
  '';

  netnsScript = ../../files/udm-netns.sh;

  # The gateway of the app's VLAN, the console's DNS server there
  resolvConf =
    n:
    "nameserver 10.${toString n.vlan}.0.1\n"
    + lib.optionalString (n.ipv6 != null) "nameserver fd2c:f4cb:63be:${toString n.vlan}::1\n";

  # Read by netns.sh: the console has no JSON tooling to read the manifest with
  netEnv =
    n:
    lib.concatStrings (
      lib.mapAttrsToList (k: v: "${k}=${v}\n") (
        {
          BRIDGE = "br${toString n.vlan}";
          MAC = n.mac;
          IPV4 = n.ipv4;
          GATEWAY4 = "10.${toString n.vlan}.0.1";
        }
        // lib.optionalAttrs (n.ipv6 != null) {
          IPV6 = n.ipv6;
          GATEWAY6 = "fd2c:f4cb:63be:${toString n.vlan}::1";
        }
      )
    );

  mkApps =
    {
      hosts,
      foxIngressCfg,
      foxMailCfg,
    }:
    let
      # Network of an app: from its host in nix (systems/x86_64-linux/landevices/udm-apps.nix)
      net =
        name:
        let
          iface = hosts.${name}.interfaces.default;
          v4 = lib.filter (a: !(lib.hasInfix ":" a)) iface.addresses;
          v6 = lib.filter (a: lib.hasInfix ":" a) iface.addresses;
        in
        {
          inherit (iface) mac;
          vlan = udmVlans.${name};
          ipv4 = lib.head v4;
          ipv6 = if v6 == [ ] then null else lib.head v6;
        };

      foxMailConfig = lib.recursiveUpdate foxMailCfg {
        # Port 25 is blocked at home: send through the SOCKS5 relay on icefox
        # (systems/x86_64-linux/icefox/mail-relay.nix), which mail leaves from
        sender = {
          proxy = "socks5://10.99.2.2:1080";
          domain = "icefox.foxden.network";
          dkim.selector = "mailer";
        };
        receiver.smtp.domain = "mailer.foxden.network";
      };

      dashboardConfig = lib.recursiveUpdate (lib.importJSON ../../../dashboard/config.json) {
        tls.cache_dir = "${root}/data/dashboard";
      };

      apps = {
        foxingress = {
          description = "foxIngress";
          exe = "foxIngress";
          bin = arm64 foxIngress.packages.x86_64-linux.default "foxIngress";
          config = pkgs.writers.writeYAML "config.yml" foxIngressCfg;
          environment.CONFIG_FILE = "${root}/apps/foxingress/config.yml";
          bindLow = true;
          memoryMax = "256M";
        };
        foxmail = {
          description = "foxMail";
          exe = "foxMail";
          bin = arm64 foxMail.packages.x86_64-linux.default "foxMail";
          config = pkgs.writers.writeYAML "config.yml" foxMailConfig;
          environment = {
            CONFIG_FILE = "${root}/apps/foxmail/config.yml";
            DATA_DIR = "${root}/data/foxmail";
          };
          memoryMax = "256M";
        };
        dashboard = {
          description = "Rack dashboard";
          exe = "foxden-dashboard";
          bin = arm64 dashboardPkg "foxden-dashboard";
          config = pkgs.writers.writeJSON "config.json" dashboardConfig;
          environment = {
            CONFIG_FILE = "${root}/apps/dashboard/config.json";
            # dns/dns.py acme-zones; the sub-user in the secrets may only write this zone
            ACME_DNS_ZONE = "status-foxden-network.acme.foxden.network";
          };
          # SNMP_COMMUNITY, UNIFI_USERNAME/UNIFI_PASSWORD, ACME_DNS_AUTH_ID/ACME_DNS_PASSWORD
          secrets = "dashboard.yaml";
          bindLow = true;
          memoryMax = "256M";
        };
      };

      # Which VLAN (bridge br<vlan> on the console) each app is on
      udmVlans = {
        foxingress = 2;
        foxmail = 2;
        dashboard = 2;
      };

      manifest = {
        inherit root;
        apps = lib.mapAttrs (
          name: app:
          {
            inherit (app) exe;
            uid = uids.${name};
            unit = "foxden-${name}.service";
            secrets = app.secrets or null;
            config = app.config.name;
          }
          // net name
        ) apps;
      };
    in
    pkgs.runCommand "udm-apps" { } (
      ''
        mkdir -p $out/units
        cp ${netnsScript} $out/netns.sh
        chmod 0755 $out/netns.sh
        cp ${pkgs.writeText "foxden-netns@.service" netnsUnit} $out/units/foxden-netns@.service
        cp ${pkgs.writeText "foxden-netns-check.service" checkService} $out/units/foxden-netns-check.service
        cp ${pkgs.writeText "foxden-netns-check.timer" checkTimer} $out/units/foxden-netns-check.timer
        cp ${pkgs.writeText "manifest.json" (builtins.toJSON manifest)} $out/manifest.json
      ''
      + lib.concatStrings (
        lib.mapAttrsToList (name: app: ''
          mkdir -p $out/apps/${name}/bin
          cp ${app.bin} $out/apps/${name}/bin/${app.exe}
          cp ${app.config} $out/apps/${name}/${app.config.name}
          cp ${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt $out/apps/${name}/cacert.pem
          cp ${pkgs.writeText "net.env" (netEnv (net name))} $out/apps/${name}/net.env
          cp ${pkgs.writeText "resolv.conf" (resolvConf (net name))} $out/apps/${name}/resolv.conf
          cp ${
            pkgs.writeText "foxden-${name}.service" (
              unitFor (
                {
                  inherit name;
                  envFile = app ? secrets;
                }
                // lib.removeAttrs app [
                  "bin"
                  "config"
                  "secrets"
                ]
              )
            )
          } $out/units/foxden-${name}.service
        '') apps
      )
    );
in
{
  inherit root;
  make =
    {
      nixosConfigurations,
      foxIngressCfg,
      foxMailCfg,
    }:
    mkApps {
      hosts = nixosConfigurations.landevices.config.foxDen.hosts.hosts;
      inherit foxIngressCfg foxMailCfg;
    };
}
