# Apps that run on the UniFi gateway itself (Dream Machine Pro Max), deployed
# by unifi/unifi.py (section apps). Each is a static arm64 binary run by the
# console's own systemd, in a network namespace of its own: a veth bridged
# into its VLAN gives it the address nix declares for it
# (landevices/udm-apps.nix), so DNS, firewall policies and
# port forwards reach it like any other host on the LAN. The console's own
# addresses can't be used, UniFi OS listens on 80/443 there.
#
# The exception is ntpd (netns = false), which runs in the console's own
# namespace: DHCP hands out each VLAN's gateway address as NTP server, and only
# the console has those.
#
# The bundle (flake output udmApps) holds, per app, apps/<name>/ (binary,
# config, CA bundle) and units/foxden-<name>.service, plus netns.sh and
# manifest.json. unifi/unifisync/apps.py copies it to root on the console and
# installs the units.
{
  nixpkgs,
  foxDenLib,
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

  ntpdPkg = import ../../packages/foxden-ntpd/package.nix {
    inherit lib pkgs;
  };

  pxedPkg = import ../../packages/foxden-pxed/package.nix {
    inherit lib pkgs;
  };

  foxIngressPkg = import ../../packages/foxingress/package.nix {
    inherit lib pkgs;
  };

  foxMailPkg = import ../../packages/foxmail/package.nix {
    inherit lib pkgs;
  };

  # What ntpd answers on: every VLAN's gateway address (routers.nix), which
  # DHCP hands out as NTP server. Not the WAN.
  ntpdListen = lib.concatMap (
    vlan:
    lib.concatMap (vip: [ "${vip.ipv4}:123" ] ++ lib.optional (vip ? ipv6) "[${vip.ipv6}]:123") (
      lib.filter (vip: vip.name == "gateway") vlan.vips
    )
  ) foxDenLib.routers.vlans;

  # Hardening every app gets. CAP_NET_BIND_SERVICE only where it listens below 1024.
  unitFor =
    {
      name,
      description,
      exe,
      environment ? { },
      envFile ? false,
      bindLow ? false,
      # In a network namespace of its own (netns.sh), or the console's
      netns ? true,
      # It leaves its sockets with systemd while it restarts. It has to support
      # that, and tell systemd when it is ready.
      fdStore ? false,
      memoryMax,
    }:
    let
      app = "${root}/apps/${name}";
      env = {
        SSL_CERT_FILE = "${app}/cacert.pem";
      }
      // environment;
      netnsLines = lib.optionalString netns (
        lib.concatStrings [
          "NetworkNamespacePath=/run/netns/${name}\n"
          "# The console's resolv.conf points at 127.0.0.1, the namespace's own loopback\n"
          "BindReadOnlyPaths=${app}/resolv.conf:/etc/resolv.conf\n"
        ]
      );
    in
    ''
      [Unit]
      Description=${description} (FoxDen, unifi/unifi.py apps)
      ${
        if netns then
          ''
            Requires=foxden-netns@${name}.service
            BindsTo=foxden-netns@${name}.service
            After=foxden-netns@${name}.service
          ''
        else
          ''
            After=network-online.target
            Wants=network-online.target
          ''
      }
      [Service]
      ${
        if fdStore then
          "Type=notify\nNotifyAccess=main\nFileDescriptorStoreMax=1\nLimitNOFILE=65536"
        else
          "Type=simple"
      }
      ExecStart=${app}/bin/${exe}
      ${
        lib.concatStrings (lib.mapAttrsToList (k: v: "Environment=${k}=${v}\n") env)
      }${lib.optionalString envFile "EnvironmentFile=${root}/secrets/${name}.env\n"}${netnsLines}User=foxden-${name}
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
    ntpd = 61004;
    upsguard = 61005;
    pxe = 61006;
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
  restoreScript = ../../files/udm-restore.sh;

  # Root's SSH keys on the console, kept by restore.sh as a block of
  # /root/.ssh/authorized_keys (lines outside it are left alone)
  sshKeys = [
    "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBN/lwUU7uvM/G/4HdEg4SJ2YaEq2SK8mwMcdPmRZBQ6w4+RykvUAJi3cVLBeI8Ng3vW3faDIW2HU2P4qF4y+kDM= doridian@fennec"
    "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBNhmxwlcA26Dee8lNV3rSDxZeC+Q8xDC80iwLDO9d9smSZ4qBAcLGZrjV4mRyVI0omNG/VyB10VCQrS52E+QqrQ= doridian@capefox"
    # .forgejo/workflows/apply.yml (UNIFI_SSH_KEY), from the runners only
    ''from="10.6.11.0/24",restrict ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJfxS49nd8wLN/SuLW2R+bvJnNfuXhpn/DmCjkdA9N7Z foxden-ci-apply''
  ];

  # Puts users, SSH keys and units back from ${root} at every boot, in case a
  # firmware update removed them (files/udm-restore.sh)
  restoreUnit = ''
    [Unit]
    Description=Restore the FoxDen apps from ${root} (unifi/unifi.py apps)
    After=local-fs.target
    Before=ssh.service multi-user.target

    [Service]
    Type=oneshot
    RemainAfterExit=yes
    ExecStart=${root}/restore.sh

    [Install]
    WantedBy=multi-user.target
  '';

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
      snmpCommunity,
      foxIngressCfg,
      foxMailCfg,
    }:
    let
      hostIPv4 =
        name:
        foxDenLib.util.removeIPCidr (
          lib.findFirst (
            a: !(lib.hasInfix ":" a)
          ) (throw "${name} has no IPv4 address") hosts.${name}.interfaces.default.addresses
        );

      # Network of an app: from its host in nix (landevices/udm-apps.nix)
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
          bin = arm64 foxIngressPkg "foxIngress";
          config = pkgs.writers.writeYAML "config.yml" foxIngressCfg;
          environment.CONFIG_FILE = "${root}/apps/foxingress/config.yml";
          bindLow = true;
          # Restarts keep connections open (foxingress/README.md, "Restarts")
          fdStore = true;
          memoryMax = "256M";
        };
        foxmail = {
          description = "foxMail";
          exe = "foxMail";
          bin = arm64 foxMailPkg "foxMail";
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
        # Powers the NVR off when ups-rack runs low, and back on afterwards. Not
        # this console: it would stay off, with no way to reach it, if mains
        # returned before the UPS is empty.
        # (dashboard/README.md, "UPS shutdown"). It names IP addresses, so
        # that it works without DNS.
        upsguard = {
          description = "UPS shutdown for the NVR";
          exe = "foxden-upsguard";
          bin = arm64 dashboardPkg "foxden-upsguard";
          config = pkgs.writers.writeJSON "config.json" {
            listen = ":9641";
            ups = {
              address = hostIPv4 "ups-rack";
              mac = hosts.ups-rack.interfaces.default.mac;
              community = snmpCommunity;
            };
            # The console itself, which UniFi would have a UPS paired through
            coordinator_mac = "74:fa:29:86:a1:0b";
            consoles = [
              {
                name = "nvr";
                url = "https://nvr.foxden.network";
                address = "${hostIPv4 "nvr"}:443";
                token_env = "TOKEN_NVR";
                on_battery = "5m";
                runtime = "10m";
                # pdu-rack; off_watts is what it may draw while powered off
                # (it takes about 37 W running)
                outlet = {
                  mac = hosts.pdu-rack.interfaces.default.mac;
                  index = 12;
                  off_watts = 10;
                };
              }
            ];
            # Turns the NVR back on after an outage the UPS lasted through
            restore = {
              controller = {
                url = "https://router.foxden.network";
                address = "10.${toString udmVlans.upsguard}.0.1:443";
              };
              after = "10m";
              min_charge = 50;
              state_file = "${root}/data/upsguard/state.json";
            };
          };
          environment.CONFIG_FILE = "${root}/apps/upsguard/config.json";
          # TOKEN_NVR: what the NVR was paired with;
          # UNIFI_USERNAME/UNIFI_PASSWORD: a local admin, to switch the outlet
          secrets = "upsguard.yaml";
          memoryMax = "64M";
        };
        # Boots machines on lan into the installer. The image itself isn't part of
        # the app: pxe/deploy.sh puts it into the app's data (pxe/README.md).
        pxe = {
          description = "Network boot server";
          exe = "foxden-pxed";
          bin = arm64 pxedPkg "foxden-pxed";
          config = pkgs.writers.writeJSON "config.json" {
            tftp = ":69";
            http = ":80";
            root = "${root}/data/pxe/current";
          };
          environment.CONFIG_FILE = "${root}/apps/pxe/config.json";
          bindLow = true;
          memoryMax = "64M";
        };
        # systemd-timesyncd keeps the console's clock (from tinytime), this hands it out
        ntpd = {
          description = "NTP server";
          exe = "foxden-ntpd";
          bin = arm64 ntpdPkg "foxden-ntpd";
          config = pkgs.writers.writeJSON "config.json" {
            listen = ntpdListen;
            # tinytime first, as for the console's own NTP client
            # (unifi/unifisync/ntp.py, which only takes IPv4 and hostnames)
            upstreams = [
              "10.1.0.123"
              "fd2c:f4cb:63be:1::7b"
              "pool.ntp.org"
              "time.apple.com"
            ];
          };
          environment.CONFIG_FILE = "${root}/apps/ntpd/config.json";
          bindLow = true;
          netns = false;
          memoryMax = "64M";
        };
      };

      # Which VLAN (bridge br<vlan> on the console) each app is on
      udmVlans = {
        foxingress = 2;
        foxmail = 2;
        dashboard = 2;
        upsguard = 2;
        pxe = 2;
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
          // lib.optionalAttrs (app.netns or true) (net name)
        ) apps;
      };
    in
    pkgs.runCommand "udm-apps" { } (
      ''
        mkdir -p $out/units $out/ssh
        cp ${netnsScript} $out/netns.sh
        cp ${restoreScript} $out/restore.sh
        chmod 0755 $out/netns.sh $out/restore.sh
        cp ${
          pkgs.writeText "authorized_keys" (lib.concatMapStrings (k: k + "\n") sshKeys)
        } $out/ssh/authorized_keys
        cp ${
          pkgs.writeText "users" (
            lib.concatStrings (lib.mapAttrsToList (name: _: "${name} ${toString uids.${name}}\n") apps)
          )
        } $out/users
        cp ${pkgs.writeText "foxden-restore.service" restoreUnit} $out/units/foxden-restore.service
        cp ${pkgs.writeText "foxden-netns@.service" netnsUnit} $out/units/foxden-netns@.service
        cp ${pkgs.writeText "foxden-netns-check.service" checkService} $out/units/foxden-netns-check.service
        cp ${pkgs.writeText "foxden-netns-check.timer" checkTimer} $out/units/foxden-netns-check.timer
        cp ${pkgs.writeText "manifest.json" (builtins.toJSON manifest)} $out/manifest.json
      ''
      + lib.concatStrings (
        lib.mapAttrsToList (
          name: app:
          ''
            mkdir -p $out/apps/${name}/bin
            cp ${app.bin} $out/apps/${name}/bin/${app.exe}
            cp ${app.config} $out/apps/${name}/${app.config.name}
            cp ${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt $out/apps/${name}/cacert.pem
          ''
          + lib.optionalString (app.netns or true) ''
            cp ${pkgs.writeText "net.env" (netEnv (net name))} $out/apps/${name}/net.env
            cp ${pkgs.writeText "resolv.conf" (resolvConf (net name))} $out/apps/${name}/resolv.conf
          ''
          + ''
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
          ''
        ) apps
      )
    );
in
{
  inherit root;
  make =
    {
      hosts,
      snmpCommunity,
      foxIngressCfg,
      foxMailCfg,
    }:
    mkApps {
      inherit
        hosts
        snmpCommunity
        foxIngressCfg
        foxMailCfg
        ;
    };
}
