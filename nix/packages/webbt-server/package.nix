# WebBT Server: the native messaging host behind the WebBT Firefox extension
# (addons.mozilla.org/firefox/addon/webbt, id webbt@ff), which brings Web Bluetooth
# to Firefox over BlueZ. Firefox finds it through programs.firefox.nativeMessagingHosts.
{ lib, pkgs, ... }:
let
  # Renovate bumps this and regenerates src-hash.txt, then cargo-hash.txt
  # (renovate-local.json)
  # renovate: datasource=github-tags depName=stevennyman/webbt
  version = "0.6.0";
in
pkgs.rustPlatform.buildRustPackage {
  pname = "webbt-server";
  inherit version;

  src = pkgs.fetchFromGitHub {
    owner = "stevennyman";
    repo = "webbt";
    tag = version;
    hash = lib.trim (builtins.readFile ./src-hash.txt);
  };
  sourceRoot = "source/rust_server";

  cargoHash = lib.trim (builtins.readFile ./cargo-hash.txt);

  nativeBuildInputs = [ pkgs.pkg-config ];
  buildInputs = [ pkgs.dbus ];

  # The manifest the upstream installer writes, pointing at the store
  postInstall = ''
    mkdir -p $out/lib/mozilla/native-messaging-hosts
    cat > $out/lib/mozilla/native-messaging-hosts/webbt.server.json <<JSON
    {
      "name": "webbt.server",
      "description": "Web Bluetooth Extension Server",
      "path": "$out/bin/BLEServer",
      "type": "stdio",
      "allowed_extensions": ["webbt@ff"]
    }
    JSON
  '';

  meta = {
    description = "Native messaging host for the WebBT (Web Bluetooth) Firefox extension";
    homepage = "https://github.com/stevennyman/webbt";
    license = lib.licenses.mit;
    platforms = lib.platforms.linux;
    mainProgram = "BLEServer";
  };
}
