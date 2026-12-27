# The dotfiles in doridian's home, for modules/nixos/users/doridian.nix and
# modules/darwin/doridian.nix
{ pkgs, endpoint }:
let
  dotfiles = "${pkgs.foxden-dotfiles}/share/foxden-dotfiles";
in
{
  xdg.configFile."fish/config.fish".source = "${dotfiles}/config.fish";

  home.file = {
    ".gitconfig".source = "${dotfiles}/user/gitconfig-${if endpoint then "endpoint" else "server"}";
    ".ssh/config".source = "${dotfiles}/user/ssh.config";
    ".screenrc".source = "${dotfiles}/user/screenrc";
    ".terraformrc".source = "${dotfiles}/user/terraformrc";
    ".tmux.conf".source = "${dotfiles}/user/tmux.conf";
    ".wezterm.lua".source = "${dotfiles}/user/wezterm.lua";
  };
}
