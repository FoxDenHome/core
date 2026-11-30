{ lib, pkgs, ... }:
# doridian's dotfiles (fish, git, ssh, tmux, ...) from dotfiles/ at the repo root.
# modules/nixos/users/doridian.nix links them into the home on every host.
pkgs.stdenvNoCC.mkDerivation {
  pname = "foxden-dotfiles";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../../../dotfiles;
    fileset = lib.fileset.unions [
      ../../../dotfiles/config.fish
      ../../../dotfiles/fish.conf.d
      ../../../dotfiles/bin
      ../../../dotfiles/aux
      ../../../dotfiles/user
    ];
  };

  buildInputs = [ pkgs.python3 ];

  dontConfigure = true;
  dontBuild = true;

  # config.fish finds fish.conf.d, bin and aux next to itself
  installPhase = ''
    runHook preInstall
    mkdir -p $out/share
    cp -r . $out/share/foxden-dotfiles
    chmod +x $out/share/foxden-dotfiles/bin/*
    patchShebangs --host $out/share/foxden-dotfiles/bin
    # bass looks for python3/python on PATH, which servers don't have; use the one
    # set-led's shebang already pulls in
    substituteInPlace $out/share/foxden-dotfiles/fish.conf.d/functions/bass.fish \
      --replace-fail 'command python3 -sS' 'command ${pkgs.python3}/bin/python3 -sS' \
      --replace-fail 'command python -sS' 'command ${pkgs.python3}/bin/python3 -sS'
    runHook postInstall
  '';

  meta = {
    description = "doridian's dotfiles";
    platforms = lib.platforms.linux;
  };
}
