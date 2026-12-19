{
  lib,
  pkgs,
  config,
  foxDenLib,
  hostName,
  ...
}:
let
  cfg = config.foxDen.deviceCerts;

  # Eaton cards and tinyden make their own key and get a CSR signed (by lego
  # in devicecert), everything else gets a certificate from security.acme
  ownKey = device: device.type == "eaton" || device.type == "tinyden";
  acmeDevices = lib.filterAttrs (_: device: !ownKey device) cfg.devices;
  # tinyden takes its certificate without a login
  radiusDevices = lib.filterAttrs (_: device: device.type != "tinyden") cfg.devices;
in
{
  options.foxDen.deviceCerts = with lib.types; {
    enable = lib.mkEnableOption ''
      Let's Encrypt certificates for the web UIs of UPS/ATS network cards,
      NetCmdr KVM switches and tinyden.
      DNS-01 goes through _acme-challenge.<fqdn>, a CNAME into the ClouDNS zone
      devicecerts-<hostName>.acme.foxden.network (dns/dns.py acme-zones). The
      devicecerts-acme secret holds the API sub-user that may write that zone
      as CLOUDNS_SUB_AUTH_ID=<id> and CLOUDNS_AUTH_PASSWORD=<password>. The cards log in to oauth-jit-radius (which has to run
      on this host) as the static RADIUS user devicecerts, whose password is
      DEVICECERTS_PASSWORD=<password> in the devicecerts-radius secret
    '';
    devices = lib.mkOption {
      type = attrsOf (
        submodule (
          { name, ... }:
          {
            options = {
              type = lib.mkOption {
                type = enum [
                  "eaton"
                  "cyberpower"
                  "netcmdr"
                  "tinyden"
                ];
              };
              fqdn = lib.mkOption {
                type = str;
                default = "${name}.foxden.network";
              };
              address = lib.mkOption {
                type = foxDenLib.types.ipv4WithoutCidr;
                description = "Address the card sends RADIUS requests from (unused for tinyden)";
              };
            };
          }
        )
      );
      default = { };
    };
  };

  config = lib.mkIf cfg.enable {
    sops.secrets = config.lib.foxDen.sops.mkIfAvailable {
      devicecerts-acme = { };
      devicecerts-radius = { };
    };

    foxDen.services.oauth-jit-radius = {
      staticUsers.devicecerts = {
        groups = [ "superadmins" ];
        allowedIPs = lib.mapAttrsToList (_: device: device.address) radiusDevices;
        passwordVariable = "DEVICECERTS_PASSWORD";
      };
      environmentFiles = config.lib.foxDen.sops.mkIfAvailable [
        config.sops.secrets.devicecerts-radius.path
      ];
    };

    security.acme = lib.mkIf (acmeDevices != { }) (
      config.lib.foxDen.sops.mkIfAvailable {
        acceptTerms = true;
        certs = lib.mapAttrs' (
          _: device:
          lib.nameValuePair device.fqdn {
            email = "ssl@foxden.network";
            # The cards only take RSA keys
            keyType = "rsa2048";
            # After an upload the CyberPower cards serve the new certificate
            # with their old key for ~10 minutes, so keep the key the same
            # across renewals
            extraLegoRenewFlags = [ "--reuse-key" ];
            dnsProvider = "cloudns";
            environmentFile = config.sops.secrets.devicecerts-acme.path;
          }
        ) acmeDevices;
      }
    );

    foxDen.dns.records = lib.mapAttrsToList (_: device: {
      fqdn = "_acme-challenge.${device.fqdn}";
      type = "TXT";
      value = "acme";
      ttl = 300;
      dynDns = true;
      acmeGroup = "devicecerts-${hostName}";
      horizon = "external";
    }) cfg.devices;

    foxDen.firewall.rules = lib.concatLists (
      lib.mapAttrsToList (
        name: device:
        let
          allow = port: proto: {
            table = "filter";
            chain = "forward";
            action = "accept";
            source = {
              host = hostName;
            };
            destination = {
              host = name;
              system = "landevices";
            };
            dstport = port;
            protocol = "tcp";
            comment = "devicecerts-${hostName}-${name}-allow-${proto}";
          };
        in
        [ (allow 443 "https") ]
        # tinyden hands out its CSR and takes the certificate over HTTP: it
        # has no HTTPS before it has a certificate
        ++ lib.optional (device.type == "tinyden") (allow 80 "http")
      ) cfg.devices
    );

    environment.persistence."/nix/persist/foxden/services".directories = [
      {
        directory = "/var/lib/devicecerts";
        mode = "u=rwx,g=,o=";
      }
    ];

    systemd.services = lib.mapAttrs' (
      name: device:
      lib.nameValuePair "devicecert-${name}" (
        lib.mkIf config.foxDen.sops.available {
          description = "Web UI certificate of ${device.fqdn}";
          after = [
            "network-online.target"
          ]
          ++ lib.optional (!ownKey device) "acme-${device.fqdn}.service";
          wants = [ "network-online.target" ];
          path = [
            pkgs.lego
            pkgs.openssl
          ]
          ++ lib.optional (device.type == "netcmdr") pkgs.netcmdr;
          startAt = "*-*-* 04:00:00";
          serviceConfig = {
            Type = "oneshot";
            Restart = "no";
            UMask = "0077";
            EnvironmentFile = [
              config.sops.secrets.devicecerts-radius.path
            ]
            ++ lib.optional (ownKey device) config.sops.secrets.devicecerts-acme.path;
            Environment = [
              "DEVICECERTS_USERNAME=devicecerts"
              # For lego (eaton, tinyden): the resolver security.acme uses
              "LEGO_DNS_RESOLVERS=${config.security.acme.defaults.dnsResolver}"
            ];
            ExecStart = [
              "${pkgs.devicecert}/bin/devicecert ${device.type} ${device.fqdn} ${
                if ownKey device then "/var/lib/devicecerts/${name}" else "/var/lib/acme/${device.fqdn}"
              }"
            ];
          };
        }
      )
    ) cfg.devices;
  };
}
