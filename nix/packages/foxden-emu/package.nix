{
  pkgs,
  lib,
  ...
}:
let
  nostalgistVersion = "0.23.0";

  nostalgistTgz = pkgs.fetchurl {
    url = "https://registry.npmjs.org/nostalgist/-/nostalgist-${nostalgistVersion}.tgz";
    hash = "sha256-UpCZs5kxEbb2+A5kX1Mhtf18OHNOVIBquIMLPmAuI8o=";
  };

  libretro = import ./libretro.nix { inherit pkgs lib; };

  # Core name (<name>_libretro.js) -> its repo under github.com/libretro, the commit and
  # its hash, and how to build it (libretro.nix mkCore; defaults to `make -f Makefile`).
  # A core links statically against RetroArch's libretro-common, so it has to match
  # RetroArch's (README.md): each is its newest commit that does. fceumm, snes9x and
  # picodrive have moved past RetroArch 1.22.2's, so they stay at their last commit
  # before it (2025-11-20).
  cores = {
    fceumm = {
      repo = "libretro-fceumm";
      rev = "4070514256875f83edecbedc6d52eac58d87bc60";
      hash = "sha256-QAXY2AHTMO3PKu3jcyBfSNOUUBZ3NCUgFmct6yzKlYk=";
      makefile = "Makefile.libretro";
    };
    snes9x = {
      repo = "snes9x";
      rev = "5a40cd5514e63e691e39141d64267798357a1424";
      hash = "sha256-GTPZkU+UWtghnF2EjSdW+3onprD8FdXvCE5oDb612Hg=";
      dir = "libretro";
    };
    genesis_plus_gx = {
      repo = "Genesis-Plus-GX";
      rev = "51348f65738b0c75f4b8b4488fbc67645e3769af";
      hash = "sha256-dDkUm2SJv30MVd2KXcSL0Bj0bf0x/DrwG7JkrOF7hLk=";
      makefile = "Makefile.libretro";
    };
    picodrive = {
      repo = "picodrive";
      rev = "046e5ff91eb4bfa728e51e01304ff73cf6b4ee96";
      hash = "sha256-uoUqap7hMg8C2Ouud0UTtkWeZbtga9GVqSipHZK90/s=";
      fetchSubmodules = true;
      makefile = "Makefile.libretro";
    };
    gambatte = {
      repo = "gambatte-libretro";
      rev = "b14881d382d251c75dcf465ccc9e0f1e1bb39ca9";
      hash = "sha256-Yv6mnNRooUbvj48AoOEA5hHkossgWiDLhbQKCko28AY=";
    };
    mgba = {
      repo = "mgba";
      rev = "0756cfb071bf1031b60777cfa02efa360a015c32";
      hash = "sha256-/yo07LKkWrsW5YkskjX+iJC2wuGaixYZ8MN1wuBVO44=";
      cmake = true;
      cmakeFlags = [
        "-DLIBMGBA_ONLY=ON"
        "-DBUILD_LIBRETRO=ON"
        "-DLIBRETRO_STATIC=ON"
        "-DSKIP_LIBRARY=ON"
        # crc32 from zlib, which RetroArch links (-sUSE_ZLIB), instead of its own copy
        "-DCMAKE_C_FLAGS=-DHAVE_CRC32"
      ];
    };
    mednafen_pce_fast = {
      repo = "beetle-pce-fast-libretro";
      rev = "2e08e70fdb558ad865b738d48ffab5b03c4716e7";
      hash = "sha256-GVoQ3YAIsOBc3WKf9CBy20nE+ybtJxRqb13orXp+WZQ=";
    };
    mednafen_ngp = {
      repo = "beetle-ngp-libretro";
      rev = "a50d5ac288a81f2104ddf43195a4efdd15c72227";
      hash = "sha256-Zh+8JLkTcrLxjueQvaIhdOxHpl6Uf5ZRQ/cMNPHLVhk=";
    };
    mednafen_wswan = {
      repo = "beetle-wswan-libretro";
      rev = "4b01295838ea89e3f1355bbe4cb5cf98aa6108cd";
      hash = "sha256-vCkh6duAEK/Am5oy1SYybE75gcc3idpd3Uvjt09a9uA=";
    };
    vecx = {
      repo = "libretro-vecx";
      rev = "dccff5402a16d1ea7c112095a8e42632bf149506";
      hash = "sha256-N6Erh5f3ASHa3cPyrugRb1AGRltF/AwWeEUAraSZ6UM=";
    };
    mednafen_vb = {
      repo = "beetle-vb-libretro";
      rev = "3d8052cfee21bf3987545edc684c37f150155d4f";
      hash = "sha256-bOunXXR9VhyYQuoilkm4LnPR5r6h4tybORCOUOAZtfY=";
    };
    stella2014 = {
      repo = "stella2014-libretro";
      rev = "7d1361e407e63f29e52892655069e5fb4096e691";
      hash = "sha256-jIDuexx2SgQbqXsSl1EDH2ji65JKXFDX6AevEf3QwJQ=";
    };
    prosystem = {
      repo = "prosystem-libretro";
      rev = "8a88014287c7a01cd568067e5a557d0a2b2a051f";
      hash = "sha256-xvfx/bypYiPal92v4m7xBRtnlKzYYtDXyRFebJpAVQQ=";
    };
    handy = {
      repo = "libretro-handy";
      rev = "bc55d462f0b2d6b073ea93dc552ebd73cec60fd1";
      hash = "sha256-g0b5TaUa4nm6uPosWW+kp68NX7VQKBkBeG4YAZY4TRo=";
    };
    gearcoleco = {
      owner = "drhelius";
      repo = "Gearcoleco";
      rev = "c6412a616329fbf01cc5229d7f88db0a04993bb6";
      hash = "sha256-3nhpcj4bFQMJBM2JYIP/h+BfjqrnVXxp/Ty2x8Z48bU=";
      dir = "platforms/libretro";
    };
    puae = {
      repo = "libretro-uae";
      rev = "f239f06419b39829881cd3b4d4511ea4a54df4a3";
      hash = "sha256-+hEo6B42Bdvx4+IPHdDXJanMMevdzkc9b/7m1J8wIVA=";
      # Its stubs for unused features (input recording, bridgeboard, sound cards)
      # disagree with the real functions' signatures, which traps in wasm
      # The player's absolute mouse and drive sound toggle (src/play.ts), which it calls
      # directly: RetroArch's web build can't change core options while a game runs
      patches = [
        ./patches/puae-signatures.patch
        ./patches/puae-foxden.patch
      ];
      exportedFunctions = [
        "foxden_set_mouse_absolute"
        "foxden_mouse_tracking"
        "foxden_set_floppy_volume"
      ];
      # An archive: its emscripten target otherwise links a .bc that Emscripten 6
      # makes a finished module of
      makeFlags = [ "STATIC_LINKING_LINK=1" ];
      # IPF images without capsimg: a port of MAME's decoder (BSD-3-Clause) in place
      # of PUAE's capsimg glue (README.md)
      postPatch = "cp ${./puae-ipf/caps.c} sources/src/caps/caps.c";
    };
  };

  builtCores = lib.mapAttrs libretro.mkCore cores;

  # Versions the URLs of nostalgist.js and the cores (src/play.ts), so they can be cached long
  cacheKey = builtins.substring 0 12 (
    builtins.hashString "sha256" (
      builtins.unsafeDiscardStringContext (
        builtins.toJSON {
          inherit nostalgistVersion;
          cores = lib.mapAttrs (_: core: core.outPath) builtCores;
        }
      )
    )
  );
in
pkgs.stdenvNoCC.mkDerivation {
  pname = "foxden-emu";
  version = nostalgistVersion;

  # The pages (www/) and the player's scripts (src/*.ts, emitted next to them by tsc)
  src = lib.fileset.toSource {
    root = ./.;
    fileset = lib.fileset.unions [
      ./www
      ./src
      ./tsconfig.json
    ];
  };

  nativeBuildInputs = [
    pkgs.gzip
    pkgs.typescript
  ];

  dontConfigure = true;

  # Type-checked against Nostalgist's own declarations, from the same package
  buildPhase = ''
    runHook preBuild
    tar -xzf ${nostalgistTgz} -C "$TMPDIR" package/dist/nostalgist.js package/dist/nostalgist.d.ts package/license
    cp "$TMPDIR/package/dist/nostalgist.d.ts" src/nostalgist.d.ts
    tsc -p .
    runHook postBuild
  '';

  installPhase = ''
    dest=$out/share/foxden-emu
    mkdir -p $dest/cores
    cp -r --no-preserve=mode,ownership www/. out/. $dest/

    substituteInPlace $dest/play.js \
      --replace-fail "from './nostalgist.js';" "from './nostalgist.js?v=@cacheKey@';" \
      --replace-fail '@cacheKey@' '${cacheKey}'

    install -m644 "$TMPDIR/package/dist/nostalgist.js" $dest/nostalgist.js
    install -m644 "$TMPDIR/package/license" $dest/nostalgist.LICENSE

    ${lib.concatStrings (
      lib.mapAttrsToList (name: core: ''
        install -m644 -t $dest/cores ${core}/${name}_libretro.js ${core}/${name}_libretro.wasm
      '') builtCores
    )}

    # For nginx gzip_static
    find $dest -type f \( -name '*.wasm' -o -name '*.js' \) -exec gzip -9 -k -n {} +
  '';

  passthru = {
    inherit (libretro) retroarch;
    cores = builtCores;
  };
}
