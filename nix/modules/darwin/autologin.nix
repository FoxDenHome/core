# Logs an account in at the Mac's screen after every boot. Without anyone logged in there,
# audiomxd (macOS 27) starts a Bluetooth helper that needs a user over and over, which takes
# more than a whole core. The account has no rights, and nobody knows its password.
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.foxDen.autoLogin;
  user = "desktop";
in
{
  options.foxDen.autoLogin.enable = lib.mkEnableOption "logging in an unprivileged account at boot (needs FileVault off)";

  config = lib.mkIf cfg.enable {
    users.knownUsers = [ user ];
    users.users.${user} = {
      uid = 542;
      description = "Automatic login";
      home = "/Users/${user}";
      createHome = true;
      shell = "/bin/zsh";
    };

    # macOS keeps the password in /etc/kcpassword, for root only. sysadminctl doesn't say
    # with its exit code whether it worked
    system.activationScripts.etc.text = lib.mkAfter ''
      autoLoginUser="$(defaults read /Library/Preferences/com.apple.loginwindow autoLoginUser 2>/dev/null)" || autoLoginUser=""
      if [ "$autoLoginUser" != ${user} ] || ! [ -s /etc/kcpassword ]; then
        echo "setting up automatic login..." >&2
        password="$(${lib.getExe pkgs.openssl} rand -hex 16)"
        dscl . -passwd /Users/${user} "$password"
        sysadminctl -autologin set -userName ${user} -password "$password" >&2 || true
        unset password
        if ! [ -s /etc/kcpassword ]; then
          echo "warning: automatic login could not be set up. Is FileVault on?" >&2
        fi
      fi
    '';
  };
}
