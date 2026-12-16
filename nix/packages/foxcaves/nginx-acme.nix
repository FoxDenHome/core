# nginx-acme (https://github.com/nginx/nginx-acme): ACMEv2 certificates for nginx, as an
# nginx module. Not in nixpkgs yet; taken from nyanloutre's init-nginx-acme-module branch.
{
  fetchFromGitHub,
  lib,
  runCommand,
  rustPlatform,
  openssl,
  cargo,
  rustc,
  pkg-config,
  mkNginxPlugin,
}:
mkNginxPlugin (finalAttrs: {
  pname = "acme";
  version = "0.4.1";

  src =
    let
      src = fetchFromGitHub {
        name = "acme";
        owner = "nginx";
        repo = "nginx-acme";
        tag = "v${finalAttrs.version}";
        hash = "sha256-+Nvjij/2g0AM97mhYYjkbfhhuxdFS61hx+JwtV+IwIY=";
      };
    in
    # nginx builds the module itself (with cargo, offline), so vendor its crates into the source
    runCommand "nginx-acme-vendored"
      {
        nativeBuildInputs = [ rustPlatform.cargoSetupHook ];
        cargoDeps = rustPlatform.importCargoLock { lockFile = "${src}/Cargo.lock"; };
      }
      ''
        mkdir -p $out
        cp -r ${src}/* $out/

        runHook postUnpack
        cp -r cargo-vendor-dir $out/
        cp -r .cargo $out/
      '';

  preConfigure = ''
    export NGX_RUSTC_OPT="--config ${finalAttrs.src}/.cargo/config.toml"
    export OPENSSL_NO_VENDOR=1
  '';

  buildInputs = [
    openssl
    cargo
    rustPlatform.bindgenHook
    rustc
    pkg-config
  ];

  meta = {
    description = "Automatic certificate management (ACMEv2) for nginx";
    homepage = "https://github.com/nginx/nginx-acme";
    license = lib.licenses.asl20;
  };
})
