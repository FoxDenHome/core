# doridian's dotfiles (dotfiles/ at the repo root, pkgs.foxden-dotfiles), linked into the
# home by home-manager on every host. Workstations add packages and services in
# profiles/workstation/home.nix.
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.foxDen.dotfiles;
  dotfiles = "${pkgs.foxden-dotfiles}/share/foxden-dotfiles";
  # Servers get doridian from Kanidm; workstations declare a local user (profiles/workstation/users.nix)
  fromKanidm = config.foxDen.services.kanidm.login;

  # Symlinks the old ~/dotfiles checkout (install.fish/update.fish) made
  legacyLinks = [
    ".config/fish/config.fish"
    ".config/environment.d"
    ".config/modprobed-db.conf"
    ".config/pipewire/pipewire.conf.d"
    ".gitconfig"
    ".screenrc"
    ".ssh/config"
    ".terraformrc"
    ".tmux.conf"
    ".wezterm.lua"
  ];
in
{
  options.foxDen.dotfiles = {
    enable = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = "Deploy doridian's dotfiles into their home";
    };
    endpoint = lib.mkEnableOption "the endpoint gitconfig (SSH commit signing, git-lfs) instead of the server one";
  };

  config = lib.mkIf cfg.enable {
    # Creates no account (Kanidm provides it, with the same uid), but gives
    # home-manager the user's name, uid and home
    users.users.doridian = lib.mkIf fromKanidm {
      enable = false;
      isNormalUser = true;
      uid = 2006;
      group = "users";
    };

    # Its User= only resolves through kanidm-unixd
    systemd.services.home-manager-doridian = lib.mkIf fromKanidm {
      wants = [ "kanidm-unixd.service" ];
      after = [ "kanidm-unixd.service" ];
    };

    # A restored home already has files here; move them aside instead of failing activation
    home-manager.backupFileExtension = "hm-backup";

    home-manager.users.doridian =
      { lib, ... }:
      {
        home.stateVersion = config.system.stateVersion;

        xdg.configFile."fish/config.fish".source = "${dotfiles}/config.fish";

        home.file = {
          ".gitconfig".source = "${dotfiles}/user/gitconfig-${if cfg.endpoint then "endpoint" else "server"}";
          ".ssh/config".source = "${dotfiles}/user/ssh.config";
          ".screenrc".source = "${dotfiles}/user/screenrc";
          ".terraformrc".source = "${dotfiles}/user/terraformrc";
          ".tmux.conf".source = "${dotfiles}/user/tmux.conf";
          ".wezterm.lua".source = "${dotfiles}/user/wezterm.lua";
        };

        # Remove them before home-manager checks for collisions, so it doesn't back
        # them up, and environment.d stops pointing into the old checkout
        home.activation.dropLegacyDotfiles = lib.hm.dag.entryBefore [ "checkLinkTargets" ] ''
          for f in ${lib.escapeShellArgs legacyLinks}; do
            f="$HOME/$f"
            [ -L "$f" ] || continue
            case "$(readlink "$f")" in
              /nix/store/*) ;;
              dotfiles/* | */dotfiles/*) run rm $VERBOSE_ARG "$f" ;;
            esac
          done
        '';
      };
  };
}
