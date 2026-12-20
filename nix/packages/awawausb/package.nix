# awawausb: the native stub behind the awawausb WebUSB Firefox extension
# (id awawausb@arcanenibble.com). Firefox finds it through
# programs.firefox.nativeMessagingHosts. It opens /dev/bus/usb as the user, so a
# device needs a udev rule granting access (uaccess) before a page can use it.
{ lib, pkgs, ... }:
let
  # Renovate bumps this and regenerates src-hash.txt, then cargo-hash.txt
  # (renovate-local.json)
  # renovate: datasource=github-tags depName=ArcaneNibble/awawausb
  version = "0.2";
in
pkgs.rustPlatform.buildRustPackage {
  pname = "awawausb";
  inherit version;

  src = pkgs.fetchFromGitHub {
    owner = "ArcaneNibble";
    repo = "awawausb";
    tag = "v${version}";
    hash = lib.trim (builtins.readFile ./src-hash.txt);
  };
  # The stub depends on ../usb-ch9
  cargoRoot = "native-stub";
  buildAndTestSubdir = "native-stub";
  cargoHash = lib.trim (builtins.readFile ./cargo-hash.txt);

  postInstall = ''
    mkdir -p $out/lib/mozilla/native-messaging-hosts
    cat > $out/lib/mozilla/native-messaging-hosts/awawausb_native_stub.json <<JSON
    {
      "name": "awawausb_native_stub",
      "description": "Allows WebUSB extension to access USB devices",
      "path": "$out/bin/awawausb-native-stub",
      "type": "stdio",
      "allowed_extensions": ["awawausb@arcanenibble.com"]
    }
    JSON
  '';

  meta = {
    description = "Native messaging stub for the awawausb WebUSB Firefox extension";
    homepage = "https://github.com/ArcaneNibble/awawausb";
    license = lib.licenses.bsd0;
    platforms = lib.platforms.linux;
    mainProgram = "awawausb-native-stub";
  };
}
