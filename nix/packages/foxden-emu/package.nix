{
  pkgs,
  lib,
  ...
}:
let
  retroarchBuildVersion = "v1.22.2";
  nostalgistVersion = "0.23.0";

  nostalgistTgz = pkgs.fetchurl {
    url = "https://registry.npmjs.org/nostalgist/-/nostalgist-${nostalgistVersion}.tgz";
    hash = "sha256-UpCZs5kxEbb2+A5kX1Mhtf18OHNOVIBquIMLPmAuI8o=";
  };

  # Core name -> hash of its zip (holds <core>_libretro.js and .wasm)
  cores = {
    fceumm = "sha256-yJASaSOhNYa3c1xKVR5gEK/gbtBZ3I/etrVdj63yzx4=";
    snes9x = "sha256-DVCw4YYHr4fAxu0tkGj8/RlRS+CbAEBowrXwZ4NJnvQ=";
    genesis_plus_gx = "sha256-e9Dzbu9vYeY1QaD1HDzOy4pxOSNdnDc0c5rNnEJJs8g=";
    picodrive = "sha256-VuxsANQ+ISzGD9uv5YhrUFTNMJ2mAHCiZ9a7HESOErM=";
    gambatte = "sha256-pMQEIOiZf7Nf4QVEUrUsllzI3QqyApCORgn3LVYM9aM=";
    mgba = "sha256-0ZU3HD6mJskkbp06uC3tTZPz+Z+FY0rxWIckzETUdkQ=";
    mednafen_pce_fast = "sha256-ANFrEaH/+AMOB+cyLebkQiy8VX70YQu1+ZkJBwk7iy0=";
    mednafen_ngp = "sha256-Y8lADXHkfkchmAHcM2Pj1tIiBdf1JO6vxrY5M+MVR/I=";
    mednafen_wswan = "sha256-aJp5YGwQVmGkNoBeR+Kk/jtAkIxk5TMrLwxOHVY1vyc=";
    vecx = "sha256-Yyewm5N1eYYTbe35qr7Ep/I2Z9T0M3u6jlHAUykkkWI=";
    mednafen_vb = "sha256-YFubmv3OQpI1PpNXX9ripEBI0QB2h6u4lnr2ZMn62fY=";
  };

  # Versions the URLs of nostalgist.js and the cores (play.js), so they can be cached long
  cacheKey = builtins.substring 0 12 (
    builtins.hashString "sha256" (
      builtins.toJSON {
        inherit retroarchBuildVersion nostalgistVersion cores;
      }
    )
  );

  coreZips = lib.mapAttrs (
    core: hash:
    pkgs.fetchurl {
      url = "https://github.com/arianrhodsandlot/retroarch-emscripten-build/raw/${retroarchBuildVersion}/retroarch/${core}_libretro.zip";
      inherit hash;
    }
  ) cores;
in
pkgs.stdenvNoCC.mkDerivation {
  pname = "foxden-emu";
  version = nostalgistVersion;

  src = ./www;

  nativeBuildInputs = [
    pkgs.unzip
    pkgs.gzip
  ];

  dontConfigure = true;
  dontBuild = true;

  installPhase = ''
    dest=$out/share/foxden-emu
    mkdir -p $dest/cores
    cp -r --no-preserve=mode,ownership . $dest/

    substituteInPlace $dest/play.js --replace-fail '@cacheKey@' '${cacheKey}'

    tar -xzf ${nostalgistTgz} -C "$TMPDIR" package/dist/nostalgist.js package/license
    install -m644 "$TMPDIR/package/dist/nostalgist.js" $dest/nostalgist.js
    install -m644 "$TMPDIR/package/license" $dest/nostalgist.LICENSE

    ${lib.concatStrings (
      lib.mapAttrsToList (core: zip: ''
        unzip -q -o -d $dest/cores ${zip} ${core}_libretro.js ${core}_libretro.wasm
      '') coreZips
    )}

    # For nginx gzip_static
    find $dest -type f \( -name '*.wasm' -o -name '*.js' \) -exec gzip -9 -k -n {} +
  '';
}
