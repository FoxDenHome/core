# foxcompute (foxcompute/): the hub that agents (Claude) ask for machines over MCP, and
# the agent on every host that tells it what the host is and how busy it is.
{
  foxDenLib,
  nixpkgs,
  pkgs,
  lib,
  config,
  hostName,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.foxcompute;
  agentConfig = config.foxDen.services.foxcompute-agent;

  adminListen = "127.0.0.1:8080";
  machineListen = "127.0.0.1:8081";
  stateDir = "/var/lib/foxcompute";

  # Every host reports with this one; made by hand once, no use for anything else
  agentTokenSecret = "foxcompute-agent-token";

  hubConfigFile = pkgs.writers.writeJSON "foxcompute.json" {
    listen_admin = adminListen;
    listen_machine = machineListen;
    public_url = "https://${services.getFirstFQDN config svcConfig}";
    state_file = "${stateDir}/state.json";
    agent_dir = "${pkgs.foxcompute.hub}/share/foxcompute";
    agent_token_file = "/run/credentials/foxcompute.service/agent-token";
    limits = {
      inherit (svcConfig.limits) servers hours;
      hourly_price = svcConfig.limits.hourlyPrice;
      request_price = svcConfig.limits.requestPrice;
    };
    # What install.sh installs on machines without NixOS: the same as here
    nix = {
      inherit (pkgs.nix) version;
      nixpkgs = nixpkgs.rev;
    };
    kanidm_url = "https://auth.foxden.network";
    ssh_users = svcConfig.sshUsers;
    mail = {
      server = "${config.lib.foxDen.mailerHost}:2525";
      from = svcConfig.mailFrom;
      to = svcConfig.mailTo;
    };
  };

  agentMetaFile = pkgs.writers.writeJSON "foxcompute-agent.json" {
    inherit (agentConfig)
      description
      ssh
      tags
      claimable
      priority
      ;
    logins = if agentConfig.logins.enable then agentConfig.logins.count else 0;
    login_port = agentConfig.logins.port;
    reserve_threads = agentConfig.reserve.threads;
    reserve_memory_gb = agentConfig.reserve.memoryGB;
  };
  nvidia = config.foxDen.nvidia.enable;
in
{
  options.foxDen.services.foxcompute =
    with lib.types;
    {
      limits = {
        servers = lib.mkOption {
          type = ints.positive;
          default = 3;
          description = "Most servers rented at the same time";
        };
        hours = lib.mkOption {
          type = ints.positive;
          default = 168;
          description = "Longest time a server can be asked for at once";
        };
        hourlyPrice = lib.mkOption {
          type = number;
          default = 3;
          description = "Highest price of a server per hour, in the provider's currency (EUR or USD)";
        };
        requestPrice = lib.mkOption {
          type = number;
          default = 100;
          description = "Highest price of one request in all, in the provider's currency";
        };
      };
      sshUsers = lib.mkOption {
        type = listOf str;
        default = [ "doridian" ];
        description = "People whose SSH keys in Kanidm can log in to claims, and to rented servers as root";
      };
      mailFrom = lib.mkOption {
        type = str;
        default = "foxcompute@foxden.network";
        description = "Sender of the mails about requests (the host's email.allowedFrom must have it)";
      };
      mailTo = lib.mkOption {
        type = str;
        default = "alerts@doridian.net";
        description = "Who is told that a request waits for approval";
      };
    }
    // services.http.mkOptions {
      name = "foxcompute hub";
    };

  options.foxDen.services.foxcompute-agent = with lib.types; {
    enable = lib.mkOption {
      type = bool;
      default = true;
      description = "Report this host to foxcompute";
    };
    hub = lib.mkOption {
      type = str;
      default = "https://compute.foxden.network";
      description = "URL of the hub";
    };
    claimable = lib.mkOption {
      type = bool;
      default = true;
      description = "Let agents run work here; otherwise the host is only listed";
    };
    description = lib.mkOption {
      type = str;
      default = "";
      description = "What agents should know about the host";
    };
    ssh = lib.mkOption {
      type = str;
      default = "${hostName}.foxden.network";
      description = "Where agents ssh to";
    };
    tags = lib.mkOption {
      type = listOf str;
      default = [ ];
    };
    priority = lib.mkOption {
      type = number;
      default = 1;
      description = "Scales how eagerly the hub picks this host (1 is normal)";
    };
    reserve = {
      threads = lib.mkOption {
        type = ints.unsigned;
        default = 2;
        description = "CPU threads agents can't claim";
      };
      memoryGB = lib.mkOption {
        type = number;
        default = 8;
        description = "Memory agents can't claim, including what the host's own services use";
      };
    };
    disks = lib.mkOption {
      type = listOf str;
      default = [
        "/nix"
        "/home"
        "/tmp"
      ];
      description = "Paths whose free space to report";
    };
  };

  config = lib.mkMerge [
    (lib.mkIf (svcConfig.enable || agentConfig.enable) {
      sops.secrets.${agentTokenSecret} = config.lib.foxDen.sops.mkIfAvailable {
        sopsFile = ../../../secrets/foxcompute-agent.yaml;
      };
    })

    (lib.mkIf agentConfig.enable {
      systemd.services.foxcompute-agent = config.lib.foxDen.sops.mkIfAvailable {
        description = "Reports this host to foxcompute";
        wants = [ "network-online.target" ];
        after = [ "network-online.target" ];
        wantedBy = [ "multi-user.target" ];

        serviceConfig = {
          # Only root can read the memory modules' table
          ExecStartPre = "-+${pkgs.coreutils}/bin/install -m 0444 /sys/firmware/dmi/tables/DMI /run/foxcompute-agent/dmi";
          ExecStart = lib.escapeShellArgs (
            [
              (lib.getExe pkgs.foxcompute)
              "-hub"
              agentConfig.hub
              "-token-file"
              "/run/credentials/foxcompute-agent.service/token"
              "-meta"
              agentMetaFile
              "-dmi"
              "/run/foxcompute-agent/dmi"
              "-pci-ids"
              "${pkgs.hwdata}/share/hwdata/pci.ids"
              "-disks"
              (lib.concatStringsSep "," agentConfig.disks)
            ]
            ++ lib.optionals agentConfig.logins.enable [
              "-orders"
              "/run/foxcompute-agent/orders.json"
              "-logins"
              "/run/foxcompute-logins/status.json"
            ]
            ++ lib.optional (agentConfig.logins.enable && agentConfig.logins.untrusted) "-untrusted"
            ++ lib.optionals nvidia [
              "-nvidia-smi"
              "${lib.getBin config.hardware.nvidia.package}/bin/nvidia-smi"
            ]
          );
          LoadCredential = "token:${config.sops.secrets.${agentTokenSecret}.path}";
          RuntimeDirectory = "foxcompute-agent";
          Restart = "always";
          RestartSec = 5;

          # foxcompute-logins does what needs rights
          DynamicUser = true;
          CapabilityBoundingSet = "";
          DevicePolicy = "closed";
          DeviceAllow = lib.optionals nvidia (map (dev: "${dev} rw") config.foxDen.services.gpu.devices);
          LockPersonality = true;
          NoNewPrivileges = true;
          ProtectClock = true;
          ProtectControlGroups = true;
          ProtectHome = "read-only";
          ProtectKernelLogs = true;
          ProtectKernelModules = true;
          ProtectKernelTunables = true;
          ProtectSystem = "strict";
          RestrictAddressFamilies = [
            "AF_INET"
            "AF_INET6"
            "AF_UNIX"
          ];
          RestrictNamespaces = true;
          SystemCallArchitectures = "native";
          MemoryMax = "256M";
          Nice = 5;
        };
      };
    })

    (lib.mkIf svcConfig.enable (
      lib.mkMerge [
        (services.make {
          name = "foxcompute";
          inherit svcConfig pkgs config;
        }).config
        (services.http.make {
          inherit svcConfig pkgs config;
          name = "http-foxcompute";
          # Approving spends money
          oAuthGroup = "superadmins";
          target = "proxy_pass http://${adminListen};";
          # What agents and machines use has tokens instead of the login. It is a listener
          # of its own, so the admin API can't be reached this way whatever the path is.
          extraConfig =
            { proxyConfig, ... }:
            lib.concatMapStrings
              (location: ''
                location ${location} {
                  ${proxyConfig}
                  # The waiting tools take up to 50s
                  proxy_read_timeout 90s;
                  proxy_pass http://${machineListen};
                }
              '')
              [
                "= /mcp"
                "/v1/"
                "/agent/"
              ];
        }).config
        {
          # HETZNER_TOKEN and VULTR_API_KEY; nothing can be rented where they're empty
          sops.secrets.foxcompute = config.lib.foxDen.sops.mkIfAvailable {
            sopsFile = ../../../secrets/foxcompute.yaml;
          };

          systemd.services.foxcompute = {
            restartTriggers = [ hubConfigFile ];
            confinement.packages = [
              pkgs.foxcompute.hub
              hubConfigFile
            ];

            serviceConfig = {
              DynamicUser = true;
              StateDirectory = "foxcompute";
              StateDirectoryMode = "0700";
              EnvironmentFile = config.lib.foxDen.sops.mkIfAvailable config.sops.secrets.foxcompute.path;
              LoadCredential = config.lib.foxDen.sops.mkIfAvailable "agent-token:${
                config.sops.secrets.${agentTokenSecret}.path
              }";
              Type = "simple";
              ExecStart = "${pkgs.foxcompute.hub}/bin/foxcompute-hub -config ${hubConfigFile}";
            };

            wantedBy = [ "multi-user.target" ];
          };
        }
      ]
    ))
  ];
}
