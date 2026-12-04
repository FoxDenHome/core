{
  foxDenLib,
  pkgs,
  lib,
  config,
  ...
}:
let
  services = foxDenLib.services;

  svcConfig = config.foxDen.services.keystone;

  # Protect connects to this database itself (Find Anything), over TLS on
  # Keystone's address, so it can't be the shared foxDen PostgreSQL
  postgresql = pkgs.postgresql_17.withPackages (ps: [ ps.pgvector ]);
  pgSocketDir = "/run/keystone-postgresql";
  # Only Keystone and its database are in this group, so the socket's
  # permissions are what keeps everything else off it
  pgSocketGroup = "keystone-pg";
  pgStateDir = "/var/lib/keystone-postgresql";
  pgData = "${pgStateDir}/data";
  stateDir = "/var/lib/keystone";
  pgAdminPasswordFile = "${pgStateDir}/admin-password";

  pgHba = pkgs.writeText "keystone-pg_hba.conf" ''
    local   all             keystone                                trust
    local   all             postgres                                scram-sha-256
    hostssl unifi-protect   unifi-protect   ${svcConfig.controllerAddress}/32   scram-sha-256
  '';

  pgInit = pkgs.writeShellScript "keystone-postgresql-init" ''
    set -euo pipefail
    export PATH=${
      lib.makeBinPath [
        postgresql
        pkgs.coreutils
        pkgs.openssl
      ]
    }
    if [ ! -s ${pgData}/PG_VERSION ]; then
      umask 077
      openssl rand -hex 32 > ${pgAdminPasswordFile}
      initdb -D ${pgData} -U postgres --pwfile=${pgAdminPasswordFile} \
        --encoding=UTF8 --locale=C --auth-local=scram-sha-256 --auth-host=scram-sha-256
      openssl req -new -x509 -days 36500 -nodes -subj "/CN=keystone-postgres" \
        -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 \
        -out ${pgData}/server.crt -keyout ${pgData}/server.key 2>/dev/null
    fi
  '';

  # Same bootstrap as upstream's docker/init-protect-db.sql and
  # aio-entrypoint.sh, made idempotent so it can run on every start.
  # unifi-protect has no usable password until Protect adopts Keystone, which
  # then sets it through keystone (CREATEROLE + ADMIN on that role only).
  pgSetup = pkgs.writeShellScript "keystone-postgresql-setup" ''
    set -euo pipefail
    export PATH=${
      lib.makeBinPath [
        postgresql
        pkgs.coreutils
      ]
    }
    PGPASSWORD="$(cat ${pgAdminPasswordFile})"
    export PGPASSWORD PGHOST=${pgSocketDir} PGUSER=postgres
    pg() { psql -v ON_ERROR_STOP=1 -qtA "$@"; }

    pg -d postgres <<'EOF'
    SET client_min_messages = warning;
    DO $$ BEGIN
      IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'unifi-protect') THEN
        CREATE ROLE "unifi-protect" LOGIN;
      END IF;
      IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'keystone') THEN
        CREATE ROLE keystone LOGIN CREATEROLE;
      END IF;
    END $$;
    GRANT "unifi-protect" TO keystone WITH ADMIN TRUE, INHERIT FALSE, SET FALSE;
    EOF
    if [ "$(pg -d postgres -c "SELECT 1 FROM pg_database WHERE datname = 'unifi-protect'")" != 1 ]; then
      pg -d postgres -c "CREATE DATABASE \"unifi-protect\" OWNER \"unifi-protect\" ENCODING 'UTF8'"
    fi
    pg -d unifi-protect <<'EOF'
    SET client_min_messages = warning;
    CREATE EXTENSION IF NOT EXISTS vector;
    CREATE EXTENSION IF NOT EXISTS pg_trgm;
    CREATE EXTENSION IF NOT EXISTS intarray;
    EOF
  '';

  keystoneConfig = lib.recursiveUpdate {
    state_dir = stateDir;
    log_level = "INFO";
    controller = {
      host = svcConfig.controllerAddress;
      auto_pin_tls = true;
    };
    device = {
      hostname = "keystone";
      discovery_enabled = true;
      sync_postgres_password = true;
      postgres_admin_url = "postgresql:///postgres?host=${pgSocketDir}&user=keystone";
    };
    aiport.enabled = true;
    vision = {
      provider = "openai-compatible";
      base_url = svcConfig.vision.baseUrl;
      model = svcConfig.vision.model;
      # The 780M takes far longer per event than the dGPU upstream tunes for
      timeout_seconds = 180;
      max_concurrency = 1;
    };
    acceleration = {
      # Keystone picks which models may run on MIGraphX (AI Port detector, CLIP
      # image encoder, face, plate detector, GFPGAN); the ones with varying
      # input shapes (CLIP text encoder, plate OCR) stay on the CPU. It
      # compiles each model on first load (minutes) and caches the result in
      # <state_dir>/migraphx_cache. It retries on CPU if MIGraphX fails
      provider = if config.foxDen.amdgpu.enable then "migraphx" else "cpu";
      # Upstream measured FP16 at 2-3.5x FP32 on the 780M, with a cosine
      # similarity of at least 0.99997 to the CPU output
      migraphx_precision = "FP16";
      # Decode and downscale the AI Port camera streams on the iGPU. Keystone
      # falls back to the CPU per camera if VA-API fails
      ffmpeg_hwaccel = if config.foxDen.amdgpu.enable then "vaapi" else "none";
    };
    embeddings = {
      enabled = true;
      backend = "clip";
    };
    web = {
      enabled = true;
      bind_host = "0.0.0.0";
      port = 8088;
    };
  } svcConfig.settings;

  configFile = (pkgs.formats.yaml { }).generate "keystone.yaml" keystoneConfig;
in
{
  options.foxDen.services.keystone = {
    controllerAddress = lib.mkOption {
      type = lib.types.str;
      description = "IPv4 address of the UniFi Protect controller (Keystone only answers adoption from it)";
    };
    vision = {
      baseUrl = lib.mkOption {
        type = lib.types.str;
        description = "OpenAI-compatible endpoint serving a vision model";
      };
      model = lib.mkOption {
        type = lib.types.str;
        default = "default";
        description = "Model name sent to the endpoint";
      };
    };
    settings = lib.mkOption {
      type = lib.types.attrs;
      default = { };
      description = "Overrides merged into Keystone's config.yaml";
    };
  }
  // services.mkOptions {
    name = "Keystone (local AI Key for UniFi Protect)";
  };

  config = lib.mkIf svcConfig.enable (
    lib.mkMerge [
      (services.make {
        name = "keystone-postgresql";
        inherit svcConfig pkgs config;
      }).config
      (services.make {
        name = "keystone";
        gpu = config.foxDen.amdgpu.enable;
        inherit svcConfig pkgs config;
      }).config
      {
        # Static users: postgres (and initdb) look up their own uid, and the
        # confinement only binds /etc/passwd, where DynamicUser ones aren't
        users.groups.${pgSocketGroup} = { };
        users.groups.keystone-postgresql = { };
        users.groups.keystone = { };
        users.users.keystone-postgresql = {
          isSystemUser = true;
          group = "keystone-postgresql";
          extraGroups = [ pgSocketGroup ];
        };
        users.users.keystone = {
          isSystemUser = true;
          group = "keystone";
          extraGroups = [ pgSocketGroup ];
        };

        environment.persistence."/nix/persist/keystone" = {
          hideMounts = true;
          directories = [
            {
              directory = pgStateDir;
              user = "keystone-postgresql";
              group = "keystone-postgresql";
              mode = "u=rwx,g=,o=";
            }
            {
              directory = stateDir;
              user = "keystone";
              group = "keystone";
              mode = "u=rwx,g=,o=";
            }
          ];
        };

        systemd.services.keystone-postgresql = {
          confinement.packages = [
            postgresql
            pkgs.openssl
            pgHba
            pgInit
            pgSetup
          ];

          serviceConfig = {
            User = "keystone-postgresql";
            Group = "keystone-postgresql";
            # Confinement maps only our own uid/gid otherwise, hiding keystone-pg
            PrivateUsers = false;
            StateDirectory = "keystone-postgresql";
            StateDirectoryMode = "0700";
            RuntimeDirectory = "keystone-postgresql";
            RuntimeDirectoryMode = "0755";
            Type = "notify";
            ExecStartPre = [ pgInit ];
            ExecStart = lib.escapeShellArgs [
              "${postgresql}/bin/postgres"
              "-D"
              pgData
              "-c"
              "hba_file=${pgHba}"
              "-c"
              "listen_addresses=*"
              "-c"
              "unix_socket_directories=${pgSocketDir}"
              "-c"
              "unix_socket_group=${pgSocketGroup}"
              "-c"
              "unix_socket_permissions=0770"
              "-c"
              "ssl=on"
              "-c"
              "ssl_min_protocol_version=TLSv1.2"
              "-c"
              "ssl_cert_file=${pgData}/server.crt"
              "-c"
              "ssl_key_file=${pgData}/server.key"
              "-c"
              "password_encryption=scram-sha-256"
            ];
            ExecStartPost = [ pgSetup ];
            ExecReload = "${pkgs.coreutils}/bin/kill -HUP $MAINPID";
            KillMode = "mixed";
            KillSignal = "SIGINT";
            TimeoutSec = 120;
          };

          wantedBy = [ "multi-user.target" ];
        };

        systemd.services.keystone = {
          requires = [ "keystone-postgresql.service" ];
          after = [ "keystone-postgresql.service" ];
          restartTriggers = [ configFile ];

          confinement.packages = [
            pkgs.keystone
            configFile
          ];

          environment = {
            KEYSTONE_CONFIG = "${configFile}";
            KEYSTONE_STATE_DIR = stateDir;
            HOME = stateDir;
          };

          serviceConfig = {
            User = "keystone";
            Group = "keystone";
            # Confinement maps only our own uid/gid otherwise, hiding keystone-pg
            PrivateUsers = false;
            StateDirectory = "keystone";
            StateDirectoryMode = "0700";
            BindReadOnlyPaths = [ pgSocketDir ];
            Type = "simple";
            ExecStart = "${lib.getExe pkgs.keystone} run";
            # Keystone exits 75 to get a fresh start after losing its GPU context
            Restart = "always";
          };

          wantedBy = [ "multi-user.target" ];
        };
      }
    ]
  );
}
