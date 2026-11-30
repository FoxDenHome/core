# Exposes the Framework 16 RGB keyboard's (VIA firmware) backlight as the uled
# viauled::kbd_backlight, so upower/Plasma see it as a keyboard backlight
# (protocol from Framework's qmk_hid: https://github.com/FrameworkComputer/qmk_hid)
{
  lib,
  pkgs,
  ...
}:
pkgs.stdenv.mkDerivation {
  pname = "viauled";
  version = "1.0.0";

  src = ./src;

  nativeBuildInputs = [ pkgs.cmake ];
  buildInputs = [ pkgs.hidapi ];

  meta = {
    description = "Framework RGB keyboard (VIA) backlight as a Linux uled";
    license = lib.licenses.bsd3;
    platforms = lib.platforms.linux;
    mainProgram = "viauled";
  };
}
