# doridian's dotfiles, as on every other host. The account itself was made by macOS's setup
{ config, pkgs, ... }:
{
  system.primaryUser = "doridian";
  users.users.doridian.home = "/Users/doridian";

  # nix-darwin only sets the shell of accounts it may also delete
  system.activationScripts.postActivation.text = ''
    shell=/run/current-system/sw/bin/fish
    if [ "$(dscl . -read /Users/doridian UserShell)" != "UserShell: $shell" ]; then
      dscl . -create /Users/doridian UserShell "$shell"
    fi
  '';
  environment.shells = [ pkgs.fish ];

  home-manager.backupFileExtension = "hm-backup";
  home-manager.users.doridian = {
    imports = [
      (import ../home/doridian.nix {
        inherit pkgs;
        endpoint = false;
      })
    ];
    home.stateVersion = "26.11";
  };
}
