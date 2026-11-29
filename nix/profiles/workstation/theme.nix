# doridian's Plasma look: Shades-of-purple with a purple accent, candy-icons and
# Breeze cursors. These are only defaults (/etc/xdg): on first login with a theme
# not applied yet, startplasma writes the global theme's defaults (see
# packages/shades-of-purple-kde) to ~/.config/kdedefaults. Anything set in
# ~/.config still wins.
{ pkgs, ... }:
{
  environment.systemPackages = with pkgs; [
    shades-of-purple-kde
    candy-icons
  ];

  environment.etc."xdg/kdeglobals".text = ''
    [KDE]
    LookAndFeelPackage=Shades-of-purple

    [General]
    AccentColor=146,110,228
    LastUsedCustomAccentColor=146,110,228
  '';
}
