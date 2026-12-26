# Vacuula (https://github.com/vacuula/vacuula), the local server for the Neato
# robots, as the Docker image builds it: the Python server with the web app
# (built by vite) beside it. Run by foxDen.services.homeassistant.
#
# Renovate bumps the version and regenerates src-hash.txt, then
# pnpm-hash.txt (renovate-local.json): the source first, as the web app's
# dependencies are fetched from its pnpm-lock.yaml.
{ pkgs, lib, ... }:
let
  python3Packages = pkgs.python314Packages;

  pname = "vacuula";
  # renovate: datasource=github-tags depName=vacuula/vacuula
  version = "1.1.1";

  src = pkgs.fetchFromGitHub {
    owner = "vacuula";
    repo = "vacuula";
    tag = "v${version}";
    hash = lib.trim (builtins.readFile ./src-hash.txt);
  };

  web = pkgs.stdenvNoCC.mkDerivation (finalAttrs: {
    pname = "${pname}-web";
    inherit version src;

    pnpmDeps = pkgs.fetchPnpmDeps {
      inherit (finalAttrs) pname version src;
      sourceRoot = "${finalAttrs.src.name}/app";
      pnpm = pkgs.pnpm_10;
      fetcherVersion = 5;
      hash = lib.trim (builtins.readFile ./pnpm-hash.txt);
    };
    pnpmRoot = "app";

    nativeBuildInputs = [
      pkgs.nodejs
      pkgs.pnpm_10
      pkgs.pnpmConfigHook
    ];

    # What the Dockerfile runs (no tsc)
    buildPhase = ''
      runHook preBuild
      cd app
      pnpm exec vite build
      runHook postBuild
    '';

    installPhase = ''
      runHook preInstall
      cp -r dist $out
      runHook postInstall
    '';
  });
in
python3Packages.buildPythonApplication {
  # nixpkgs checks that it's the name in pyproject.toml
  pname = "vacuula-server";
  inherit version src;
  pyproject = true;
  sourceRoot = "${src.name}/server";

  # The server finds its files (web app, alembic.ini, migrations, the
  # certificate's openssl config) next to its venv, and its data in data/
  # there. Here those are share/vacuula and $VACUULA_DATA_DIR (/var/lib/vacuula).
  postPatch = ''
    sed -i 's/"uv_build[^"]*"/"uv_build"/' pyproject.toml
    printf 'APP_VERSION = "%s"\n' "${version}" > src/vacuula_server/_build_version.py
    substituteInPlace src/vacuula_server/constants.py \
      --replace-fail 'import sys' 'import os, sys' \
      --replace-fail 'BASE_DIR = _base_dir()' "BASE_DIR = Path(\"$out/share/vacuula\")" \
      --replace-fail 'DATA_DIR = BASE_DIR / "data"' 'DATA_DIR = Path(os.environ.get("VACUULA_DATA_DIR", "/var/lib/vacuula"))'
  '';

  build-system = [ python3Packages.uv-build ];

  # It pins exact versions
  pythonRelaxDeps = true;
  dependencies = with python3Packages; [
    alembic
    greenlet
    ifaddr
    mako
    markupsafe
    numpy
    pillow
    sqlalchemy
    typing-extensions
    tzdata
    tzlocal
    zeroconf
  ];

  # vacuula-migrate: the image's `alembic upgrade head` before it starts
  postInstall = ''
    mkdir -p $out/share/vacuula/ssl
    cp -r alembic.ini migrations $out/share/vacuula/
    cp ssl/vacuula.cnf $out/share/vacuula/ssl/
    ln -s ${web} $out/share/vacuula/web

    cat > $out/bin/vacuula-migrate <<PY
    #!${python3Packages.python.interpreter}
    from alembic.config import main
    main(argv=["-c", "$out/share/vacuula/alembic.ini", "upgrade", "head"])
    PY
    chmod +x $out/bin/vacuula-migrate
  '';

  # It makes its self-signed certificate with openssl
  makeWrapperArgs = [
    "--prefix"
    "PATH"
    ":"
    (lib.makeBinPath [ pkgs.openssl ])
  ];

  # Importing it opens its log in the data dir, so pythonImportsCheck can't;
  # migrating a fresh database checks the imports and the migrations
  doInstallCheck = true;
  installCheckPhase = ''
    runHook preInstallCheck
    export VACUULA_DATA_DIR=$(mktemp -d)
    $out/bin/vacuula-migrate
    test -s $VACUULA_DATA_DIR/vacuula.db
    test -f $out/share/vacuula/web/index.html
    runHook postInstallCheck
  '';

  passthru = { inherit web; };

  meta = {
    description = "Local server for Neato robot vacuums";
    homepage = "https://github.com/vacuula/vacuula";
    license = lib.licenses.agpl3Only;
    mainProgram = "vacuula-server";
  };
}
