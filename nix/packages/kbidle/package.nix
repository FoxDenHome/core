# Fades the viauled keyboard backlight out when the KDE session goes idle and
# back in on activity
{
  lib,
  pkgs,
  ...
}:
pkgs.stdenv.mkDerivation {
  pname = "kbidle";
  version = "1.0.0";

  src = ./src;

  nativeBuildInputs = [
    pkgs.cmake
    pkgs.kdePackages.wrapQtAppsHook
  ];
  buildInputs = [
    pkgs.kdePackages.qtbase
    pkgs.kdePackages.qtwayland
    pkgs.kdePackages.kidletime
  ];

  meta = {
    description = "Fade the keyboard backlight on KDE idle";
    license = lib.licenses.bsd3;
    platforms = lib.platforms.linux;
    mainProgram = "kbidle";
  };
}
