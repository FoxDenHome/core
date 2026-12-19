# RetroArch's Emscripten "web player" builds of libretro cores, from source: RetroArch
# linked statically with one core into <core>_libretro.{js,wasm}, as libretro's buildbot
# makes them (RetroArch's pkg/emscripten/README.md, dist-scripts/dist-cores.sh), which is
# what Nostalgist loads. Everything is built with the Emscripten in nixpkgs.
{
  pkgs,
  lib,
}:
let
  inherit (pkgs) emscripten;

  # Linked into every core with --post-js (the retroarch objects below)
  nostalgistCompat = (import ../../modules/lib/typescript.nix { }).mkScript {
    inherit pkgs;
    name = "nostalgist-compat.js";
    root = ../..;
    files = [
      ./compat
      ../../files/typescript/tsconfig.base.json
    ];
    project = "packages/foxden-emu/compat";
    entry = "packages/foxden-emu/compat/nostalgist-compat.ts";
  };

  retroarchVersion = "1.22.2";

  # The zlib port RetroArch links (-sUSE_ZLIB): Emscripten downloads it at build time,
  # so hand it over instead. Version and sha512 from tools/ports/zlib.py of the Emscripten.
  zlibPortVersion = "1.3.2";
  zlibPortUrl = "https://github.com/madler/zlib/archive/refs/tags/v${zlibPortVersion}.tar.gz";
  zlibPort = pkgs.fetchurl {
    url = zlibPortUrl;
    sha512 = "16fea4df307a68cf0035858abe2fd550250618a97590e202037acd18a666f57afc10f8836cbbd472d54a0e76539d0e558cb26f059d53de52ff90634bbf4f47d4";
  };

  # Emscripten builds its system libraries on first use into its cache, which in nixpkgs
  # only holds a few. Build the ones the cores need once, so the core builds only copy them.
  cache = pkgs.stdenvNoCC.mkDerivation {
    pname = "emscripten-cache";
    inherit (emscripten) version;
    dontUnpack = true;
    nativeBuildInputs = [ emscripten ];
    buildPhase = ''
      grep -q "^VERSION = '${zlibPortVersion}'$" ${emscripten}/share/emscripten/tools/ports/zlib.py \
        || { echo "Emscripten's zlib port is no longer ${zlibPortVersion}: update zlibPort" >&2; exit 1; }

      export HOME=$TMPDIR EM_CACHE=$TMPDIR/cache
      cp -r --no-preserve=mode ${emscripten}/share/emscripten/cache $EM_CACHE
      mkdir -p $EM_CACHE/ports/zlib
      tar -xzf ${zlibPort} -C $EM_CACHE/ports/zlib
      printf '%s' '${zlibPortUrl}' > $EM_CACHE/ports/zlib/.emscripten_url

      embuilder build zlib libc libdlmalloc libstubs libGL-webgl2-getprocaddr \
        libc++ libc++abi libc++-noexcept libc++abi-noexcept
    '';
    installPhase = ''
      cp -r $EM_CACHE $out
    '';
  };

  setupEmscripten = ''
    export HOME=$TMPDIR EM_CACHE=$TMPDIR/emscripten-cache
    cp -r --no-preserve=mode ${cache} $EM_CACHE
  '';

  # RetroArch's own objects are the same for every core, so build them once
  retroarch = pkgs.stdenvNoCC.mkDerivation {
    pname = "retroarch-emscripten";
    version = retroarchVersion;

    src = pkgs.fetchFromGitHub {
      owner = "libretro";
      repo = "RetroArch";
      tag = "v${retroarchVersion}";
      hash = "sha256-+3jgoh6OVbPzW5/nCvpB1CRgkMTBxLkYMm6UV16/cfU=";
    };

    nativeBuildInputs = [ emscripten ];

    postPatch = ''
      cp ${nostalgistCompat} emscripten/nostalgist-compat.js
      substituteInPlace Makefile.emscripten \
        --replace-fail '--extern-pre-js emscripten/pre.js' \
                       '--extern-pre-js emscripten/pre.js --post-js emscripten/nostalgist-compat.js'
    '';

    configurePhase = setupEmscripten;

    # Only the objects: each core links them with itself (mkCore)
    buildPhase = ''
      runHook preBuild
      emmake make -f Makefile.emscripten -f ${pkgs.writeText "objs.mk" "objs: $(RARCH_OBJ)"} \
        -j$NIX_BUILD_CORES LIBRETRO=dummy objs
      runHook postBuild
    '';

    installPhase = ''
      cp -r . $out
    '';
    dontFixup = true;
  };

  # A core: name is its libretro name (<name>_libretro.js). Built with
  # `make -C <dir> -f <makefile> platform=emscripten <makeFlags>`, or with CMake
  # (cmakeFlags) if cmake is set, into a static library RetroArch links.
  mkCore =
    name:
    {
      repo,
      rev,
      hash,
      owner ? "libretro",
      fetchSubmodules ? false,
      dir ? ".",
      makefile ? "Makefile",
      makeFlags ? [ ],
      cmake ? false,
      cmakeFlags ? [ ],
      patches ? [ ],
      postPatch ? "",
      # The core's own functions for the page to call (Module._<name>)
      exportedFunctions ? [ ],
    }:
    pkgs.stdenvNoCC.mkDerivation {
      pname = "libretro-${name}-emscripten";
      version = "0-unstable-${builtins.substring 0 7 rev}";

      src = pkgs.fetchFromGitHub {
        inherit
          owner
          repo
          rev
          hash
          fetchSubmodules
          ;
      };

      inherit patches postPatch;

      nativeBuildInputs = [ emscripten ] ++ lib.optional cmake pkgs.cmake;
      dontUseCmakeConfigure = true;

      configurePhase = setupEmscripten;

      buildPhase = ''
        runHook preBuild

        ${
          if cmake then
            ''
              emcmake cmake -S ${dir} -B build-emscripten -DCMAKE_BUILD_TYPE=Release ${lib.escapeShellArgs cmakeFlags}
              cmake --build build-emscripten -j$NIX_BUILD_CORES
              core=$(find build-emscripten -name '${name}_libretro*.a' -o -name '${name}_libretro*.bc' | head -n1)
            ''
          else
            ''
              emmake make -C ${dir} -f ${makefile} -j$NIX_BUILD_CORES platform=emscripten ${lib.escapeShellArgs makeFlags}
              core=$(find ${dir} -maxdepth 1 -name '${name}_libretro_emscripten.*' -print -quit)
            ''
        }
        [ -n "$core" ] || { echo "no static library of ${name} was built" >&2; exit 1; }

        # Same timestamps as the objects in the store, so make only links
        cp -r --preserve=timestamps ${retroarch} retroarch
        chmod -R u+w retroarch
        cp "$core" retroarch/libretro_emscripten.a
        ${lib.optionalString (exportedFunctions != [ ]) ''
          substituteInPlace retroarch/Makefile.emscripten --replace-fail \
            'EXPORTED_FUNCTIONS = _main,' \
            'EXPORTED_FUNCTIONS = _main,${lib.concatMapStrings (f: "_${f},") exportedFunctions}'
        ''}
        # em++: the Emscripten of libretro's buildbot (3.1.x) linked C++ cores' libc++
        # with emcc too; since 6.0.6 that takes em++ (or -sDEFAULT_TO_CXX)
        emmake make -C retroarch -f Makefile.emscripten -j$NIX_BUILD_CORES LIBRETRO=${name} LD=em++ \
          2>&1 | tee link.log
        # wasm-ld only warns when the core and RetroArch disagree on a function (a core
        # newer than RetroArch's libretro-common), and the call then traps at runtime
        if grep 'signature mismatch' link.log; then
          echo "${name} does not match RetroArch ${retroarchVersion}'s libretro-common" >&2
          exit 1
        fi

        runHook postBuild
      '';

      installPhase = ''
        install -Dm644 -t $out retroarch/${name}_libretro.js retroarch/${name}_libretro.wasm
      '';
    };
in
{
  inherit retroarchVersion retroarch mkCore;
}
