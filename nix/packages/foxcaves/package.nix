# foxCaves (foxcaves/): file and link hosting on OpenResty, run by foxDen.services.foxcaves.
#   nix build ./nix#foxcaves              production (OpenResty with the nginx ACME module)
#   nix run ./nix#foxcaves.dev.stack      dev build with MariaDB and Redis (CI's tests use it)
{ lib, pkgs, ... }:
let
  root = ../../../foxcaves;
  sub =
    path:
    lib.fileset.toSource {
      inherit root;
      fileset = root + "/${path}";
    };

  # Everything the app is built from: its store hash is the revision both halves report
  # (the frontend's and backend's must match), not core's commit
  allSrc = lib.fileset.toSource {
    inherit root;
    fileset = lib.fileset.unions (
      map (path: root + "/${path}") [
        "backend"
        "bin"
        "config"
        "frontend"
        "nginx"
      ]
    );
  };
  gitrev = builtins.substring 11 12 (toString allSrc);

  luaBuildInputs = with pkgs; [
    stdenv.cc.cc
    luajit
    gd
    pkg-config
  ];

  luaModules = with pkgs.luajitPackages; [
    luasocket
    luafilesystem
    luaossl
    cjson
  ];
  luaGitModules = [
    (pkgs.fetchFromGitHub rec {
      owner = "foxCaves";
      repo = "lua-gd";
      name = repo;
      rev = "v3.0.0";
      hash = "sha256-JdM+cbe+PKwsG6Fr/CiWz2EC8HK7HOwqQgL2v0y9qQc=";
    })
    (pkgs.fetchFromGitHub rec {
      owner = "foxCaves";
      repo = "lua-resty-cookie";
      name = repo;
      rev = "v0.1.8";
      hash = "sha256-CzHf0kgutb0aOjut2UzJ1u07bCP/ep55AQN9Gj5CK0M=";
    })
    (pkgs.fetchFromGitHub rec {
      owner = "foxCaves";
      repo = "lua-resty-aws-signature";
      name = repo;
      rev = "v0.3.1";
      hash = "sha256-z7uqj6HXqQYkIfhduFk+loHTTqD+LQtoFooc6s7H4gE=";
    })
    (pkgs.fetchFromGitHub rec {
      owner = "spacewander";
      repo = "lua-resty-base-encoding";
      name = repo;
      rev = "1.3.0";
      hash = "sha256-7L3EGhSMOAwxMJab2ZEkYL4T8bLztwWCKyhnEmGOLMo=";
    })
    (pkgs.fetchFromGitHub rec {
      owner = "fffonion";
      repo = "lua-resty-openssl";
      name = repo;
      rev = "1.7.0";
      hash = "sha256-xcEnic0aQCgzIlgU/Z6dxH7WTyTK+g5UKo4BiKcvNxQ=";
    })
    (pkgs.fetchFromGitHub rec {
      owner = "thibaultCha";
      repo = "lua-argon2-ffi";
      name = repo;
      rev = "3.0.1";
      hash = "sha256-R5q1eqY9a7dgLSpgApgy3DSMGzEgHFdQRNcLJ2HXvqU=";
    })
    (pkgs.fetchFromGitHub rec {
      owner = "GUI";
      repo = "lua-resty-mail";
      name = repo;
      rev = "v1.1.0";
      hash = "sha256-Zb77OC52NsPqqpOdanc3p+IUjNCD76H7SqvmXkWNdmQ=";
    })
    (pkgs.fetchFromGitHub rec {
      owner = "jkeys089";
      repo = "lua-resty-hmac";
      name = repo;
      rev = "0.06-1";
      hash = "sha256-CdYps8gqJqa0UzvZ8CsesEyBIb3rr0ZD+ugCr5P96NM=";
    })
    (pkgs.fetchFromGitHub rec {
      owner = "ledgetech";
      repo = "lua-resty-http";
      name = repo;
      rev = "v0.17.2";
      hash = "sha256-Ph3PpzQYKYMvPvjYwx4TeZ9RYoryMsO6mLpkAq/qlHY=";
    })
  ];

  frontendSrc = sub "frontend";
  frontend = pkgs.buildNpmPackage {
    pname = "foxcaves-frontend";
    version = "1.0.0";
    src = "${frontendSrc}/frontend";
    # Straight from package-lock.json: Renovate's lockfile updates need no hash here
    npmDeps = pkgs.importNpmLock { npmRoot = "${frontendSrc}/frontend"; };
    npmConfigHook = pkgs.importNpmLock.npmConfigHook;
    nodejs = pkgs.nodejs_24;

    env = {
      GIT_REVISION = gitrev;
    };
  };

  backend = pkgs.stdenv.mkDerivation {
    name = "foxcaves-backend";
    version = "1.0.0";

    buildInputs = luaBuildInputs;
    nativeBuildInputs = with pkgs; [
      autoPatchelfHook
    ];

    unpackPhase = ''
      mkdir -p ./r/share/foxcaves ./r/etc
      cp -r ${sub "backend"}/backend ./r/share/foxcaves/lua
      cp -r ${sub "config"}/config ./r/etc/foxcaves
      cp -r ${sub "nginx"}/nginx ./r/etc/nginx
    '';

    buildPhase = ''
      chmod +w ./r/share/foxcaves/lua/modules/foxcaves
      ${pkgs.gcc}/bin/gcc -shared -O2 -Wall -Werror -flto ./r/share/foxcaves/lua/modules/foxcaves/random.c -o ./r/share/foxcaves/lua/modules/foxcaves/random.so
      chmod -w ./r/share/foxcaves/lua/modules/foxcaves
    '';

    installPhase = ''
      mkdir -p $out
      cp -r r/* $out/
    '';
  };

  luaGitPkg = pkgs.stdenv.mkDerivation {
    name = "foxcaves-lua-git";
    version = "1.0.0";

    inherit luaGitModules;

    buildInputs = luaBuildInputs;
    nativeBuildInputs = with pkgs; [
      autoPatchelfHook
    ];

    unpackPhase = "true";

    buildPhase = ''
      mkdir -p ./r/lib ./r/share
      for pkg in $luaGitModules; do
        rm -rf ./tmp && mkdir ./tmp
        cp -r "$pkg"/* ./tmp
        find ./tmp -type d -exec chmod 755 {} +
        if [ -f ./tmp/Makefile ]; then
          fileCount="$(find ./tmp -type f '(' -iname '*.c' -o -iname '*.cpp' ')' | wc -l)"
          if [ "$fileCount" -eq 0 ]; then
            echo "No native code files found in $pkg, skipping build"
          else
            echo "Building Lua module in $pkg"
            cd ./tmp
            LUA_INCDIR=${pkgs.luajit}/include make
            cd ..
            cp ./tmp/*.so ./r/lib
          fi
        fi
        if [ -d ./tmp/lib ]; then
          cp -r ./tmp/lib/* ./r/share
        elif [ -d ./tmp/src ]; then
          cp -r ./tmp/src/* ./r/share
        else
          find ./tmp/* -maxdepth 1 -type d -print -exec cp -r '{}' ./r/share/ \;
        fi
      done
    '';

    installPhase = ''
      mkdir -p $out
      cp -r r/* $out/
    '';
  };

  openrestyPkg = pkgs.openresty.override {
    modules = [ (pkgs.callPackage ./nginx-acme.nix { }) ];
  };

  mkMain =
    openresty:
    pkgs.stdenv.mkDerivation {
      name = "foxcaves-main";
      version = "1.0.0";

      unpackPhase =
        let
          luaCPath = lib.concatStringsSep ";" (
            (map (pkg: "${pkg}/lib/lua/5.1/?.so") luaModules) ++ [ "${luaGitPkg}/lib/?.so" ]
          );
          luaPath = lib.concatStringsSep ";" (
            lib.flatten (
              map (pkg: [
                "${pkg}/share/lua/5.1/?.lua"
                "${pkg}/share/lua/5.1/?/init.lua"
              ]) luaModules
            )
            ++ [
              "${luaGitPkg}/share/?.lua"
              "${luaGitPkg}/share/?/init.lua"
            ]
          );
          envFile = ''
            export FCV_FRONTEND_ROOT='${frontend}/lib/node_modules/foxcaves-frontend/build'
            export FCV_LUA_ROOT='${backend}/share/foxcaves/lua'
            export FCV_NGINX_TEMPLATE_ROOT='${backend}/etc/nginx'
            export FCV_NGINX='${openresty}'
            export FCV_LUAJIT='${pkgs.luajit}'
            export FCV_CACERT='${pkgs.cacert}'
            export FCV_IMAGEMAGICK='${pkgs.imagemagick}'
            export CAPTCHA_FONT="${pkgs.dejavu_fonts}/share/fonts/truetype/DejaVuSans.ttf"
            export LUA_CPATH='${luaCPath}'
            export LUA_PATH='${luaPath}'
            export PATH="$PATH:${pkgs.coreutils}/bin:${pkgs.gnugrep}/bin:${pkgs.findutils}/bin"
            export LD_LIBRARY_PATH="${pkgs.libargon2}/lib"
            export GIT_REVISION='${gitrev}'
          '';
        in
        ''
          mkdir -p ./r/share/foxcaves ./r/bin
          cp -r ${sub "bin"}/bin/* ./r/bin/
          cp ${pkgs.writeText "foxcaves-env" envFile} ./r/share/foxcaves/env
        '';

      installPhase = ''
        mkdir -p $out
        cp -r r/* $out/
      '';
    };

  main = mkMain openrestyPkg;
  # Stock OpenResty: the dev build skips compiling the ACME module
  dev = mkMain pkgs.openresty;
  # Runs the given build with MariaDB and Redis, for tests and local development
  mkStack =
    pkg:
    pkgs.writeShellApplication {
      name = "foxcaves-stack";
      runtimeInputs = with pkgs; [
        coreutils
        mariadb
        redis
      ];
      runtimeEnv = {
        FOXCAVES_BIN = "${pkg}/bin/foxCaves";
        FCV_DEFAULT_CONFIG_ROOT = "${backend}/etc/foxcaves";
      };
      text = builtins.readFile ../../../foxcaves/nix/stack.sh;
    };
in
main
// {
  inherit frontend backend gitrev;
  dev = dev // {
    inherit frontend backend gitrev;
    stack = mkStack dev;
  };
}
