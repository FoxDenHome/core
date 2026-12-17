# Insta360 Link 2 webcams: plscam360, the tray app for AI tracking, privacy, position and
# picture settings. It starts with Plasma (its XDG autostart entry) and stays out of the
# tray until a camera is plugged in. The cameras' video nodes are uaccess already.
{ pkgs, ... }:
{
  environment.systemPackages = [ pkgs.plscam360 ];
}
