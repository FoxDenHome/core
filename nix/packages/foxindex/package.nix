# foxindex (foxindex/): directory listings, share links and Play buttons as an nginx module
# (Rust, ngx-rust), for the mirror and nasweb. nginx builds the module itself (with cargo,
# offline), so the package is its source with the crates vendored in: put it in
# `pkgs.nginx.override { modules = [ pkgs.foxindex ]; }`, which builds it as a dynamic module
# that the config loads with `include <nginx>/etc/nginx/dynamic-modules.conf;` (services.http
# does that).
#   pkgs.foxindex.www          browse.css, browse.js and the icons (served at /_jsindex-static/)
#   pkgs.foxindex.nginxConf    the locations that serve them
#   nix develop ./nix#foxindex cargo, with a configured nginx tree for ngx's bindings (CI uses it)
#   nix build ./nix#foxindex.tests.nginx   the unit tests, and nginx with the module under test
{
  pkgs,
  lib,
  crane,
  ...
}:
let
  craneLib = crane.mkLib pkgs;
  root = ../../../foxindex;
  version = (lib.importTOML (root + "/Cargo.toml")).workspace.package.version;

  # Only what cargo and nginx's build read, to avoid needless rebuilds
  src = lib.fileset.toSource {
    inherit root;
    fileset = lib.fileset.unions [
      (root + "/Cargo.toml")
      (root + "/Cargo.lock")
      (root + "/crates")
      (root + "/templates")
      (root + "/auto")
      (root + "/config")
      (root + "/config.make")
    ];
  };
  cargoLock.lockFile = root + "/Cargo.lock";

  vendored =
    pkgs.runCommand "foxindex-src-${version}"
      {
        nativeBuildInputs = [ pkgs.rustPlatform.cargoSetupHook ];
        cargoDeps = pkgs.rustPlatform.importCargoLock cargoLock;
      }
      ''
        cp -r ${src} $out
        chmod -R u+w $out
        runHook postUnpack
        cp -r cargo-vendor-dir .cargo $out/
      '';

  module = pkgs.mkNginxPlugin {
    pname = "foxindex";
    inherit version;
    src = vendored;
    # Loaded (load_module), not linked in: a second Rust module in the binary (nginx-acme is
    # one) would bring a second copy of Rust's std, which doesn't link
    dynamic = true;

    # config.make points cargo at the vendored crates (not NGX_RUSTC_OPT, which nginx-acme uses)
    nativeBuildInputs = with pkgs; [
      cargo
      rustc
      rustPlatform.bindgenHook
    ];

    passthru = {
      inherit www nginxConf devShell;
      tests.nginx = tests;
    };

    meta = {
      description = "Directory listings, share links and Play buttons for nginx";
      license = lib.licenses.gpl3Plus;
      platforms = lib.platforms.linux;
    };
  };

  www = pkgs.runCommand "foxindex-www-${version}" { nativeBuildInputs = [ pkgs.typescript ]; } ''
    mkdir -p $out
    cp ${root + "/www"}/*.css ${root + "/www"}/*.svg $out/
    cp ${root + "/web"}/browse.ts ${root + "/web"}/tsconfig.json .
    tsc -p tsconfig.json --outDir $out
  '';

  nginxConf = pkgs.writeText "foxindex-static.conf" ''
    location = /_jsindex-static {
      return 403;
    }
    location /_jsindex-static/ {
      alias ${www}/;
    }
  '';

  nginx = pkgs.nginx.override { modules = [ module ]; };

  # The configured (not built) nginx source the module's bindings are generated from
  nginxTree = nginx.overrideAttrs {
    pname = "nginx-configured-tree";
    outputs = [ "out" ];
    buildPhase = "true";
    installPhase = "cp -r . $out";
    dontFixup = true;
    doInstallCheck = false;
    disallowedReferences = [ ];
  };

  testArgs = {
    pname = "foxindex-tests";
    inherit version src;
    strictDeps = true;
    # Not the module itself: nginx builds that
    cargoExtraArgs = "--locked -p foxindex-core -p foxindex-nginx-tests";
    # Only the tests are of interest
    cargoBuildCommand = "true";
  };
  tests = craneLib.mkCargoDerivation (
    testArgs
    // {
      # Only depends on Cargo.lock and the manifests, so changes to our code don't compile
      # the dependencies again
      cargoArtifacts = craneLib.buildDepsOnly (testArgs // { cargoCheckCommand = "true"; });
      buildPhaseCargoCommand = "true";
      checkPhaseCargoCommand = "cargoWithProfile test ${testArgs.cargoExtraArgs}";
      doCheck = true;
      doInstallCargoArtifacts = false;
      # The tests start nginx on a loopback port
      __darwinAllowLocalNetworking = true;
      FOXINDEX_TEST_NGINX = "${nginx}/bin/nginx";
      installPhase = "touch $out";
      foxdenKeepTests = true; # Hosts skip tests otherwise (modules/nixos/skip-tests.nix)
    }
  );

  devShell = pkgs.mkShell {
    nativeBuildInputs = with pkgs; [
      cargo
      rustc
      clippy
      rustfmt
      rustPlatform.bindgenHook
      typescript
    ];
    inputsFrom = [ nginx ];
    NGINX_SOURCE_DIR = "${nginxTree}";
    NGINX_BUILD_DIR = "${nginxTree}/objs";
    FOXINDEX_TEST_NGINX = "${nginx}/bin/nginx";
  };
in
module
