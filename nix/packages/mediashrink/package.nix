# Built from ../../../mediashrink (Python, stdlib only). The check encodes a small
# generated clip with the very tools it runs with.
{ lib, pkgs, ... }:
let
  # NVENC writes HDR10's static metadata only with the headers of SDK 13; nixpkgs builds
  # with 12, whose files the verification rejects
  ffmpeg = pkgs.ffmpeg-full.override { nv-codec-headers-12 = pkgs.nv-codec-headers-13; };
  tools = [
    pkgs.coreutils
    pkgs.dovi-tool
    ffmpeg # VMAF, x265 and NVENC
    pkgs.hdr10plus_tool
    pkgs.mkvtoolnix-cli
  ];
in
pkgs.stdenvNoCC.mkDerivation {
  pname = "mediashrink";
  version = "1.0.0";

  src = lib.fileset.toSource {
    root = ../../../mediashrink;
    fileset = lib.fileset.fileFilter (file: file.hasExt "py") ../../../mediashrink;
  };

  nativeBuildInputs = [ pkgs.makeWrapper ];
  buildInputs = [ pkgs.python3 ];

  doCheck = true;
  nativeCheckInputs = tools ++ [ pkgs.python3 ];
  checkPhase = ''
    runHook preCheck
    python3 -m unittest
    runHook postCheck
  '';

  installPhase = ''
    runHook preInstall
    mkdir -p $out/share/mediashrink
    cp -r mediashrink.py shrink $out/share/mediashrink/
    makeWrapper $out/share/mediashrink/mediashrink.py $out/bin/mediashrink \
      --prefix PATH : ${lib.makeBinPath tools}
    runHook postInstall
  '';

  meta = {
    description = "Re-encodes films and shows to HEVC where that saves space without a visible loss";
    mainProgram = "mediashrink";
  };
}
