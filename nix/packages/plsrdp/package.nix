# plsrdp (plsrdp/): pre-login remote Plasma Wayland sessions over HTTPS. Its NixOS
# module is plsrdp/nix/module.nix (modules/nixos/plsrdp.nix sets these packages in it).
#   nix build ./nix#plsrdp.tests.vm-browser -L   one VM test (needs KVM)
#   nix develop ./nix#plsrdp                     Rust toolchain and tools (CI uses it)
{
  lib,
  pkgs,
  crane,
  ...
}:
let
  craneLib = crane.mkLib pkgs;
  root = ../../../plsrdp;
  version = "0.1.0";

  # Only what cargo needs, so web or Nix changes do not rebuild the Rust code.
  src = lib.fileset.toSource {
    inherit root;
    fileset = lib.fileset.unions [
      (root + "/Cargo.toml")
      (root + "/Cargo.lock")
      (lib.fileset.fileFilter (f: f.hasExt "rs" || f.name == "Cargo.toml") (root + "/crates"))
      # Wayland protocol XML compiled in by wayland-scanner.
      (lib.fileset.fileFilter (f: f.hasExt "xml") (root + "/crates"))
    ];
  };

  nativeBuildInputs = [
    pkgs.pkg-config
    pkgs.rustPlatform.bindgenHook
  ];
  buildInputs = [
    pkgs.linux-pam
    pkgs.pipewire
    pkgs.ffmpeg-headless # h264_vaapi (with libva)
  ];

  # IronRDP's web client, prebuilt from npm (self-contained ES modules with the WASM
  # inlined; versions and hashes in docs/spikes/S5.md). TODO: build from source.
  ironrdpWeb = {
    core = pkgs.fetchurl {
      url = "https://registry.npmjs.org/@devolutions/iron-remote-desktop/-/iron-remote-desktop-0.12.1.tgz";
      hash = "sha512-GH/OZDLjUiqC0PSCiv1j2iPQsa/vvkGwVMcyr1NI3KDydLS9j53Ssyvq85zc/FBxt69t3487UojOXR4fEurgPw==";
    };
    rdp = pkgs.fetchurl {
      url = "https://registry.npmjs.org/@devolutions/iron-remote-desktop-rdp/-/iron-remote-desktop-rdp-0.9.0.tgz";
      hash = "sha512-m2yf+acRpUgat8JIkHpH9BRfKhdoxJPhti4JsT1S87JOUJBl0dLTbPpOgDgCy5zY5eBDLE+gZwAUAOvfbZwLbQ==";
    };
  };

  # Static files served by plsrdpd: our page (app.ts, type-checked against the IronRDP
  # packages' own declarations and compiled to app.js) plus the vendored web client.
  web = pkgs.stdenvNoCC.mkDerivation {
    pname = "plsrdp-web";
    inherit version;
    src = lib.fileset.toSource {
      root = root + "/web";
      fileset = lib.fileset.fileFilter (f: !(f.name == ".gitignore")) (root + "/web");
    };

    nativeBuildInputs = [
      pkgs.esbuild
      pkgs.typescript
    ];

    buildPhase = ''
      runHook preBuild
      export HOME="$TMPDIR"
      mkdir types
      tar -xzf ${ironrdpWeb.core} -O package/index.d.ts > types/iron-remote-desktop.d.ts
      # Its import points into IronRDP's source tree; the core package is the same file.
      tar -xzf ${ironrdpWeb.rdp} -O package/index.d.ts \
        | sed "s|'../../iron-remote-desktop/dist/index.d.ts'|'iron-remote-desktop'|" \
        > types/iron-remote-desktop-rdp.d.ts
      tsc -p .
      esbuild app.ts --format=esm --target=es2022 --minify --sourcemap --outfile=app.js
      runHook postBuild
    '';

    installPhase = ''
      runHook preInstall
      d=$out/share/plsrdp/web
      mkdir -p $d/vendor
      cp index.html app.css app.js app.js.map $d/
      unpack() {
        tar -xzf $1 -O package/$2.js > $d/vendor/$2.js
        tar -xzf $1 -O package/package.json > $d/vendor/$2.package.json
      }
      unpack ${ironrdpWeb.core} iron-remote-desktop
      unpack ${ironrdpWeb.rdp} iron-remote-desktop-rdp
      # Served precompressed (the RDP module is ~6 MB).
      gzip -9 -k $d/vendor/*.js
      runHook postInstall
    '';

    meta = {
      description = "plsrdp web client (login page and IronRDP web component)";
      # Our page is AGPL; the vendored IronRDP modules are MIT OR Apache-2.0.
      license = with lib.licenses; [
        agpl3Plus
        mit
        asl20
      ];
    };
  };

  vmTest =
    file:
    pkgs.testers.runNixOSTest {
      imports = [ file ];
      defaults = {
        imports = [ (root + "/nix/module.nix") ];
        services.plsrdp = {
          package = lib.mkDefault plsrdp;
          webPackage = lib.mkDefault web;
        };
      };
    };
  vmTests =
    dir: filter:
    lib.mapAttrs' (
      name: _: lib.nameValuePair (lib.removeSuffix ".nix" name) (vmTest (dir + "/${name}"))
    ) (lib.filterAttrs (n: _: filter n && lib.hasSuffix ".nix" n) (builtins.readDir dir));

  commonArgs = {
    pname = "plsrdp";
    inherit
      version
      src
      nativeBuildInputs
      buildInputs
      ;
    strictDeps = true;
    doCheck = false; # CI runs the unit tests (cargo nextest, in the dev shell)
  };

  # Only depends on Cargo.lock and the manifests, so changes to our code don't compile
  # the dependencies again
  cargoArtifacts = craneLib.buildDepsOnly (
    commonArgs
    // {
      # `cargo check` leaves nothing that build could use
      cargoCheckCommand = "true";
    }
  );

  plsrdp = craneLib.buildPackage (
    commonArgs
    // {
      inherit cargoArtifacts;

      passthru = {
        inherit web;
        # The NixOS VM tests (tests/vm-*.nix), and the exploratory runs backing docs/spikes
        tests = vmTests (root + "/tests") (lib.hasPrefix "vm-");
        spikes = vmTests (root + "/tests/spikes") (_: true);

        devShell = pkgs.mkShell {
          inherit nativeBuildInputs buildInputs;
          packages = with pkgs; [
            cargo
            rustc
            clippy
            rustfmt
            cargo-nextest
            cargo-audit
            rust-analyzer
            wasm-pack
            cargo-fuzz # see fuzz/README.md
          ];
        };
      };

      meta = {
        description = "Pre-login remote Plasma Wayland sessions over HTTPS";
        license = lib.licenses.agpl3Plus;
        platforms = lib.platforms.linux;
        mainProgram = "plsrdpd";
      };
    }
  );
in
plsrdp
