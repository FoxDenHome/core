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

    # What sysadminctl -autologin does, which only works from a graphical session, so not
    # in a deploy: loginwindow reads the password from /etc/kcpassword, XORed with a key that
    # is the same on every Mac, and padded with zeros to a multiple of 12 bytes
    system.activationScripts.etc.text = lib.mkAfter ''
      autoLoginUser="$(defaults read /Library/Preferences/com.apple.loginwindow autoLoginUser 2>/dev/null)" || autoLoginUser=""
      if [ "$autoLoginUser" != ${user} ] || ! [ -s /etc/kcpassword ]; then
        echo "setting up automatic login..." >&2
        password="$(${lib.getExe pkgs.openssl} rand -hex 16)"
        dscl . -passwd /Users/${user} "$password"
        key=(125 137 82 35 210 188 221 234 163 185 31)
        rm -f /etc/kcpassword.new
        (
          umask 077
          for ((i = 0; i < 36; i++)); do
            char=0
            if ((i < ''${#password})); then
              letter="''${password:i:1}"
              printf -v char %d "'$letter"
            fi
            printf -v byte %02x "$((char ^ key[i % 11]))"
            printf %b "\\x$byte"
          done >/etc/kcpassword.new
        )
        mv -f /etc/kcpassword.new /etc/kcpassword
        unset password
        defaults write /Library/Preferences/com.apple.loginwindow autoLoginUser ${user}
      fi
    '';
  };
}
