# Flux Keyboard configurator. Adapted from https://github.com/NixOS/nixpkgs/pull/531631
# (still open); drop this once nixpkgs has polymath and hardware.flux-keyboard.
# Versions: https://fluxkeyboard.com/updates/polymath/linux/deb/
{
  lib,
  pkgs,
  ...
}:
let
  # libmdk (video playback, the startup animation) dlopens these by soname and
  # calls into them unchecked: without libva-wayland it jumps to a null
  # vaGetDisplayWl and segfaults. dlopen searches the caller's RUNPATH, and
  # autoPatchelf's runtimeDependencies only patches executables, so put them on
  # LD_LIBRARY_PATH instead.
  dlopenLibs = with pkgs; [
    libva
    libvdpau
    libglvnd
    libgbm
    libdrm
    wayland
    libx11
    libxcb
    libpulseaudio
    alsa-lib
    vulkan-loader
  ];
in
pkgs.stdenv.mkDerivation (finalAttrs: {
  strictDeps = true;
  __structuredAttrs = true;

  pname = "polymath";
  version = "1.5.0.5";

  src = pkgs.fetchurl {
    url = "https://fluxkeyboard.com/updates/polymath/linux/deb/polymath_${finalAttrs.version}_amd64.deb";
    hash = "sha256-ThmrL4h6jNZJN+DYIXQsCZPK2bWFSfyyY4I8feX9OME=";
  };

  nativeBuildInputs = with pkgs; [
    dpkg
    makeWrapper
    autoPatchelfHook
  ];

  buildInputs = with pkgs; [
    atk
    glib
    libayatana-appindicator
    libsecret
    libusb1
    libkrb5
    librsvg
    libbsd
    libxv
    libxml2_13
    libva
    gnutls
    libvdpau
    alsa-lib
    pulseaudio
    mesa
    libxscrnsaver
    libxpresent
    # New in 1.5 (bundled libssh-gcrypt)
    libgcrypt
    libgpg-error
    # The bundled libsrt-gnutls wants libnettle.so.8; gnutls brings nettle 4 now
    nettle_3
  ];

  dontBuild = true;

  installPhase = ''
    runHook preInstall

    mkdir $out
    mv usr/* $out/
    rmdir usr
    mv ./* $out/

    for script in $out/opt/polymath/waylandMonitors/*/*.sh; do
      substituteInPlace "$script" \
        --replace-fail "#!/bin/bash" "#!${pkgs.runtimeShell}"
    done

    mkdir -p $out/share/icons/hicolor/512x512/apps
    mv $out/share/pixmaps/polymath.png $out/share/icons/hicolor/512x512/apps/
    rmdir $out/share/pixmaps

    makeWrapper $out/opt/polymath/polymath $out/bin/polymath \
      --prefix PATH : ${
        lib.makeBinPath (
          with pkgs;
          [
            coreutils
            gnugrep
            xprop
            curl
            dbus
            libsecret
            # Reads the desktop's layout with `which setxkbmap` + `setxkbmap -query`
            # (or gsettings on GNOME); without it the language shows as invalid
            which
            setxkbmap
          ]
        )
      } \
      --prefix LD_LIBRARY_PATH : $out/opt/polymath/lib:${lib.makeLibraryPath dlopenLibs}

    substituteInPlace $out/share/applications/com.fluxkeyboard.polymath.desktop \
      --replace-fail "Exec=/opt/polymath/polymath" "Exec=polymath" \
      --replace-fail "Icon=/usr/share/pixmaps/polymath.png" "Icon=polymath"

    runHook postInstall
  '';

  meta = {
    description = "Flux Keyboard Software";
    homepage = "https://fluxkeyboard.com/";
    sourceProvenance = with lib.sourceTypes; [ binaryNativeCode ];
    license = lib.licenses.unfree;
    mainProgram = "polymath";
    platforms = [ "x86_64-linux" ];
  };
})
