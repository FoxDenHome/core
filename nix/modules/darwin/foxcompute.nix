# Lists the Mac at compute.foxden.network (modules/nixos/services/foxcompute.nix), and, if
# enabled, gives agents' claims logins on it (foxcompute/README.md, Macs). That does what
# foxcompute/internal/hub/install-macos.sh does on other Macs, so change both.
{
  config,
  lib,
  pkgs,
  hostName,
  ...
}:
let
  cfg = config.foxDen.services.foxcompute-agent.logins;

  # The hub's package also has the programs for every other platform
  programs = pkgs.foxcompute.overrideAttrs {
    outputs = [ "out" ];
    subPackages = [
      "cmd/foxcompute-agent"
      "cmd/foxcompute-logins"
    ];
    postInstall = "";
  };
  token = config.sops.secrets."foxcompute-agent-token".path;
  meta = pkgs.writers.writeJSON "foxcompute-agent.json" (
    {
      ssh = "${hostName}.foxden.network";
    }
    // lib.optionalAttrs cfg.enable {
      logins = cfg.count;
      login_port = cfg.port;
    }
  );

  # What the agent writes makes logins, so nothing else may run as its user then
  agentUser = if cfg.enable then "foxcompute-agent" else "nobody";
  firstUid = 60800; # the agent's; login N has this plus N
  slots = lib.range 1 cfg.count;
  login = slot: "foxcompute-${toString slot}";

  # Not in /var, a symlink that some build tools trip over
  dir = "/opt/foxcompute";
  # What a person allows a program (Full Disk Access) goes by its path and the name in its
  # signature, so it can't run from the store, where every update has another path
  program = "/usr/local/bin/foxcompute-logins";
  signature = "network.foxden.foxcompute-logins";
  label = "org.nixos.foxcompute-logins";
in
{
  options.foxDen.services.foxcompute-agent.logins = with lib.types; {
    enable = lib.mkEnableOption "logins for claims on this Mac. ${program} needs Full Disk Access, which a person has to allow once";
    count = lib.mkOption {
      type = ints.between 1 99;
      default = 8;
      description = "How many claims can be on this Mac at a time";
    };
    port = lib.mkOption {
      type = port;
      default = 2300;
      description = "Login N has the SSH port N above this one";
    };
  };

  config = lib.mkIf config.foxDen.sops.available (
    lib.mkMerge [
      {
        sops.secrets."foxcompute-agent-token" = {
          sopsFile = ../../secrets/foxcompute-agent.yaml;
          owner = agentUser;
        };

        launchd.daemons.foxcompute-agent = {
          script = ''
            /bin/wait4path ${token}
            exec ${programs}/bin/foxcompute-agent -hub https://compute.foxden.network \
              -hostname ${hostName} -token-file ${token} -meta ${meta} -disks /nix,/${lib.optionalString cfg.enable " -orders ${dir}/agent/orders.json -logins ${dir}/run/status.json -claim-uids ${toString firstUid}"}
          '';
          serviceConfig = {
            UserName = agentUser;
            RunAtLoad = true;
            KeepAlive = true;
            Nice = 5;
            StandardErrorPath = "/var/log/foxcompute-agent.log";
          };
        };
      }

      (lib.mkIf cfg.enable {
        # Each has a group of its own of the same number, as homes are open to staff. Without a home
        # here, as nix-darwin aborts the deploy if it can't resolve the path of an existing
        # user's, and those of claims come and go
        users.knownUsers = [ agentUser ] ++ map login slots;
        users.knownGroups = [ agentUser ] ++ map login slots;
        users.groups = {
          ${agentUser}.gid = firstUid;
        }
        // lib.listToAttrs (map (slot: lib.nameValuePair (login slot) { gid = firstUid + slot; }) slots);
        users.users = {
          ${agentUser} = {
            uid = firstUid;
            gid = firstUid;
          };
        }
        // lib.listToAttrs (
          map (
            slot:
            lib.nameValuePair (login slot) {
              uid = firstUid + slot;
              gid = firstUid + slot;
              shell = "/bin/zsh";
            }
          ) slots
        );

        # Runs after the users are made, and before the daemons are started. sshd's AllowUsers
        # (base.nix) keeps claims from logging in outside of their own SSH server
        system.activationScripts.etc.text = lib.mkAfter ''
          mkdir -p /opt ${dir}/agent /usr/local/bin
          chown root:wheel /opt ${dir}
          chmod 755 /opt ${dir}
          chown ${agentUser} ${dir}/agent
          chmod 700 ${dir}/agent
          touch ${dir}/.metadata_never_index # for Spotlight
          /usr/bin/tmutil addexclusion ${dir} 2>/dev/null || true

          for slot in {1..${toString cfg.count}}; do
            home="${dir}/homes/$slot"
            if [ "$(dscl . -read "/Users/foxcompute-$slot" NFSHomeDirectory)" != "NFSHomeDirectory: $home" ]; then
              dscl . -create "/Users/foxcompute-$slot" NFSHomeDirectory "$home"
            fi
            # What cron runs for a user would go on after its claim
            for file in /private/var/at/cron.deny /private/var/at/at.deny; do
              grep -qsxF "foxcompute-$slot" "$file" || echo "foxcompute-$slot" >>"$file"
            done
          done

          if [ "$(cat ${dir}/program 2>/dev/null)" != ${programs} ] || ! [ -x ${program} ]; then
            echo "installing foxcompute-logins..." >&2
            install -m 755 ${programs}/bin/foxcompute-logins ${program}.new
            /usr/bin/codesign --force --sign - --identifier ${signature} \
              --requirements '=designated => identifier "${signature}"' ${program}.new
            mv -f ${program}.new ${program}
            # The logins there are stay
            if launchctl print system/${label} >/dev/null 2>&1; then
              launchctl kickstart -k system/${label}
            fi
            echo ${programs} >${dir}/program
          fi
        '';

        # Nothing here is in /nix, and it must be this program itself that launchd starts, as
        # that is what macOS looks at for Full Disk Access
        launchd.daemons.foxcompute-logins.serviceConfig = {
          ProgramArguments = [
            program
            "-slots"
            (toString cfg.count)
            "-port"
            (toString cfg.port)
            "-dir"
            dir
            "-run-dir"
            "${dir}/run"
            "-orders"
            "${dir}/agent/orders.json"
            "-sshd"
            "/usr/sbin/sshd"
            "-path"
            "/run/current-system/sw/bin:/nix/var/nix/profiles/default/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
          ];
          RunAtLoad = true;
          KeepAlive = true;
          StandardErrorPath = "/var/log/foxcompute-logins.log";
        };
      })
    ]
  );
}
