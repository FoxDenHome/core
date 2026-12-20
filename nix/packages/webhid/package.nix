# WebHID: the native side of the WebHID Firefox extension
# (addons.mozilla.org/firefox/addon/webhid, id webhid@k4zoku.dev). Firefox finds
# both of its native messaging hosts through programs.firefox.nativeMessagingHosts;
# with "Daemon as NM host" on in the extension's options it spawns the daemon as the
# user, who reaches hidraw through the udev rules' uaccess (security keys excluded).
{ lib, pkgs, ... }:
let
  # Renovate bumps this and regenerates src-hash.txt, then cargo-hash.txt
  # (renovate-local.json)
  # renovate: datasource=github-tags depName=OpenPolyfill/WebHID
  version = "3.3.4";
in
pkgs.rustPlatform.buildRustPackage {
  pname = "webhid";
  inherit version;

  src = pkgs.fetchFromGitHub {
    owner = "OpenPolyfill";
    repo = "WebHID";
    tag = "v${version}";
    hash = lib.trim (builtins.readFile ./src-hash.txt);
  };
  cargoRoot = "crates";
  buildAndTestSubdir = "crates";
  cargoHash = lib.trim (builtins.readFile ./cargo-hash.txt);

  # The rustc wrapper in .cargo/config.toml patches hidapi (patches/) as it builds
  postPatch = ''
    patchShebangs .cargo/rustc-wrapper.sh
  '';

  nativeBuildInputs = [ pkgs.pkg-config ];
  # hidapi's linux-native backend and the hotplug monitor use libudev
  buildInputs = [ pkgs.systemdLibs ];

  # Hardware and socket tests
  doCheck = false;

  postInstall = ''
    install -Dm644 manifests/72-webhid.rules $out/lib/udev/rules.d/72-webhid.rules
    nm=$out/lib/mozilla/native-messaging-hosts
    mkdir -p $nm
    sed "s|{{NM_BIN}}|$out/bin/webhid-native-messaging|" manifests/webhid.forwarder_nm_host.json \
      > $nm/webhid.forwarder_nm_host.json
    sed "s|{{DAEMON_BIN}}|$out/bin/webhid-daemon|" manifests/webhid.daemon_nm_host.json \
      > $nm/webhid.daemon_nm_host.json
  '';

  meta = {
    description = "Native messaging host and hidraw daemon for the WebHID Firefox extension";
    homepage = "https://github.com/OpenPolyfill/WebHID";
    license = lib.licenses.mit;
    platforms = lib.platforms.linux;
    mainProgram = "webhid-daemon";
  };
}
