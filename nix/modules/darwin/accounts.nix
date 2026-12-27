# What the accounts and daemons that nix-darwin makes for us still need
{
  config,
  lib,
  pkgs,
  ...
}:
let
  # Daemons that log, as a user who can't make files in /var/log
  logs = lib.filter (daemon: daemon.UserName != null && daemon.StandardErrorPath != null) (
    lib.mapAttrsToList (_: daemon: daemon.serviceConfig) config.launchd.daemons
  );
  users = lib.filter (name: !lib.hasPrefix "_nixbld" name && config.users.users ? ${name}) (
    config.users.knownUsers
  );
in
{
  # Runs before the daemons are started
  system.activationScripts.etc.text = lib.mkAfter (
    lib.concatMapStrings (daemon: ''
      touch ${daemon.StandardErrorPath}
      chown ${daemon.UserName} ${daemon.StandardErrorPath}
    '') logs
    # sysadminctl makes accounts with an empty password, which anything on the Mac could
    # log in with. Nobody needs to know the new one: they're only used with SSH keys or by launchd
    + lib.concatMapStrings (name: ''
      if dscl . -authonly ${name} "" >/dev/null 2>&1; then
        echo "locking the password of ${name}..." >&2
        dscl . -passwd /Users/${name} "$(${lib.getExe pkgs.openssl} rand -hex 32)"
      fi
    '') users
  );
}
