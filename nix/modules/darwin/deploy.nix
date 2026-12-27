# deploy.yml on Macs: like modules/nixos/deploy/push.nix with maintenance.nix' update.sh.
# The firewall rule is in landevices/ci-firewall.nix.
{
  config,
  lib,
  pkgs,
  hostName,
  foxDenLib,
  ...
}:
let
  flake = "git+https://git.foxden.network/FoxDen/core?dir=nix";
  updateScript = "/etc/foxden/nixos/update.sh";

  switch = pkgs.writeShellScript "darwin-switch.sh" ''
    set -euo pipefail
    # After a boot, sshd is there a while before the Nix daemon
    for _ in {1..60}; do
      nix store info --store daemon >/dev/null 2>&1 && break
      echo "waiting for the Nix daemon..."
      sleep 2
    done
    set -x
    rev="$(nix flake metadata --refresh --json ${lib.escapeShellArg flake} | jq -er .locked.rev)"
    exec darwin-rebuild switch --flake ${lib.escapeShellArg flake}"&rev=$rev#${hostName}"
  '';
in
{
  options.foxDen.deploy.push.enable = lib.mkEnableOption "Enable push updates";

  config = lib.mkMerge [
    {
      environment.etc."foxden/nixos/update.sh".source = pkgs.writeShellScript "darwin-update.sh" ''
        set -euo pipefail
        if [ "$(/usr/bin/id -u)" != 0 ]; then
          exec /usr/bin/sudo -H ${updateScript}
        fi
        export PATH=${
          lib.makeBinPath [
            config.nix.package
            pkgs.coreutils
            pkgs.findutils
            pkgs.git
            pkgs.jq
          ]
        }:/run/current-system/sw/bin:/usr/bin:/bin:/usr/sbin:/sbin

        # The update goes on when the connection breaks, so it writes to a file, which is
        # shown here. One at a time: a second one waits, then takes the newest commit
        trap "" HUP
        mkdir -p /var/log/foxden-update
        find /var/log/foxden-update -type f -mtime +30 -delete
        log="$(mktemp "/var/log/foxden-update/$(date +%Y%m%d-%H%M%S).XXXXXX")"
        /usr/bin/lockf -k /run/foxden-update.lock ${switch} >"$log" 2>&1 </dev/null &
        pid=$!
        tail -n +1 -f --pid="$pid" "$log"
        wait "$pid"
      '';
    }
    (lib.mkIf config.foxDen.deploy.push.enable {
      users.knownUsers = [ "nixpush" ];
      users.users.nixpush = {
        uid = 540;
        description = "Deploys from CI";
        home = "/var/lib/nixpush";
        createHome = true;
        shell = "/bin/bash";
        openssh.authorizedKeys.keys = [ foxDenLib.deploy.authorizedKey ];
      };
      services.openssh.allowUsers = [ "nixpush" ];
      security.sudo.extraConfig = ''
        nixpush ALL=(root) NOPASSWD: ${updateScript} ""
      '';
    })
  ];
}
