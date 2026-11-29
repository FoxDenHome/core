# EliverLara's Shades-of-purple for Plasma: global theme, Plasma style, window
# decoration (Aurorae), color schemes, Konsole and Kvantum. The global theme's
# defaults are changed to what doridian runs (see profiles/workstation/theme.nix).
{ pkgs, ... }:
pkgs.stdenvNoCC.mkDerivation {
  pname = "shades-of-purple-kde";
  version = "0-unstable-2026-03-20";

  src = pkgs.fetchFromGitHub {
    owner = "EliverLara";
    repo = "Shades-of-purple-gtk";
    rev = "515e5cb2462860f7314fc3445abae5f9d404afca";
    hash = "sha256-HsjzSgcCHfEOOel0iFoMMaPdHN/CiWYsQ6TO4xUR2gw=";
  };

  dontBuild = true;

  installPhase = ''
    runHook preInstall

    share=$out/share
    lnf=$share/plasma/look-and-feel/Shades-of-purple
    mkdir -p $share/plasma/look-and-feel $share/plasma/desktoptheme \
      $share/aurorae/themes $share/color-schemes $share/konsole $share/Kvantum
    cp -r kde/plasma/look-and-feel/Shades-of-purple $lnf
    cp -r kde/plasma/desktoptheme/Shades-of-purple $share/plasma/desktoptheme/
    cp -r kde/aurorae/Shades-of-purple $share/aurorae/themes/
    cp -r kde/kvantum/Shades-of-purple $share/Kvantum/
    cp kde/color-schemes/ShadesOfPurple.colors $share/color-schemes/
    cp ${../../files/kde/ShadesOfPurpleFoxDen.colors} $share/color-schemes/ShadesOfPurpleFoxDen.colors
    cp kde/konsole/Shades-of-purple.colorscheme $share/konsole/

    # Plasma 6 only reads metadata.json for global themes
    rm $lnf/metadata.desktop
    cp ${./lookandfeel-metadata.json} $lnf/metadata.json

    # Upstream picks Kvantum and Sweet_cursors, neither installed here
    cat > $lnf/contents/defaults <<'EOF'
    [kdeglobals][KDE]
    widgetStyle=Breeze

    [kdeglobals][General]
    ColorScheme=ShadesOfPurpleFoxDen

    [kdeglobals][Icons]
    Theme=candy-icons

    [kcminputrc][Mouse]
    cursorTheme=breeze_cursors

    [plasmarc][Theme]
    name=Shades-of-purple

    [kwinrc][org.kde.kdecoration2]
    library=org.kde.kwin.aurorae
    theme=__aurorae__svg__Shades-of-purple
    EOF

    runHook postInstall
  '';
}
