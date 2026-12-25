{ pkgs, lib, ... }:
let
  # Upstream's Linux build is the AppImage (packaging/appimage); this builds the same binaries
  # with build-linux.sh and installs the AppDir layout unpacked, so AppRun and the launcher find
  # everything where they expect it. The data folder (settings, prepared game, saves) falls back
  # to ~/.local/share/driveclub-recomp, as the store is not writable.
  rev = "f3d162126c60408cb5c27b0d6744b61cbddadb38";
  appdir = "lib/driveclub-recomp";
in
pkgs.clangStdenv.mkDerivation {
  pname = "driveclub-recomp";
  version = "0-unstable-2026-12-12";

  src = pkgs.fetchFromGitHub {
    owner = "OverkillLabs3";
    repo = "driveclub-recomp";
    inherit rev;
    hash = "sha256-wDEB86c0IJyn+GN44Fsn1xQExQ+PgjspHwM7/MteMc0=";
  };

  # Upstream PRs not merged yet, each as a diff on top of the ones before it (416 conflicts with
  # 418 in Rasterizer::DispatchRecord; the resolution is in its patch), then local changes.
  patches = [
    # feat(appimage): build SDL3 with Wayland so the game can present HDR10
    ./patches/01-pr369-sdl3-wayland-hdr10.patch
    # Windscreen rain: 4096x2048 droplet atlas, exact 2x2 MSAA sample locations, launcher controls
    ./patches/02-pr414-windscreen-rain.patch
    # GPU optimizations: skip dead TAA/history, fuse/tile DriveAA, SPIR-V FFMA + HW interp
    ./patches/03-pr418-gpu-optimizations.patch
    # CPU performance optimizations across Vulkan rasterizer, caches, sync, and LibAtrac9
    ./patches/04-pr416-cpu-optimizations.patch
    # 3840x1600 (21:9) resolution patch and launcher entries, the red zone fix's code cave moved
    # clear of the DLC loader stub, and an Extent2D assignment newer Vulkan-Hpp rejects
    ./patches/05-local-3840x1600-redzone-cave-extent2d.patch
    # The game's rev lights on a Logitech HID++ wheel (G923 for Xbox and PC), over hidraw
    ./patches/06-local-wheel-rev-lights.patch
  ];

  nativeBuildInputs = with pkgs; [
    cmake
    ninja
    pkg-config
    glslang
    protobuf
    makeWrapper
  ];

  buildInputs = with pkgs; [
    vulkan-headers
    vulkan-loader
    vulkan-memory-allocator
    sdl3
    ffmpeg
    fmt
    boost
    xxhash
    zydis
    robin-map
    protobuf
    nlohmann_json
    openssl
    zlib
    libpng
    miniupnpc
    libx11
  ];

  # cmake is only driven by build-linux.sh
  dontUseCmakeConfigure = true;

  postPatch = ''
    patchShebangs build-linux.sh
    # The build tree's rpath; the installed one is $ORIGIN-relative
    substituteInPlace build-linux.sh --replace-fail ' -Wl,-rpath,"$PWD/out/gpu"' ""
  '';

  buildPhase = ''
    runHook preBuild
    export BB_LTO=ON BB_PGO=off
    if ! bash build-linux.sh; then
      cat out/gpu-build.log || true
      exit 1
    fi
    runHook postBuild
  '';

  installPhase = ''
    runHook preInstall
    root=$out/${appdir}
    port=$root/usr/share/driveclub-recomp
    install -Dm755 out/driveclub-probe $root/usr/bin/driveclub-probe
    install -Dm755 out/driveclub-prepare $root/usr/bin/driveclub-prepare
    install -Dm755 out/driveclub-launcher $root/usr/bin/driveclub-launcher
    install -Dm755 out/gpu/libbbgpu.so $root/usr/lib/driveclub-recomp/gpu/libbbgpu.so
    install -Dm755 packaging/appimage/AppRun $root/AppRun
    install -Dm644 launcher/assets/fonts/001futura-webfont.ttf $port/fonts/001futura-webfont.ttf
    install -Dm644 packaging/release/trophies.tsv $port/trophies.tsv
    install -Dm644 patches/DriveClub.xml $port/patches/DriveClub.xml
    echo "$version" > $port/version.txt

    # AppRun takes its own directory from APPDIR, and the command the launcher and an in-game
    # restart run again (--play) from APPIMAGE.
    makeWrapper $root/AppRun $out/bin/driveclub-recomp \
      --set APPDIR $root \
      --set APPIMAGE $out/bin/driveclub-recomp \
      --prefix PATH : ${
        lib.makeBinPath (
          with pkgs;
          [
            coreutils
            gawk
            findutils
            gnugrep
          ]
        )
      }

    install -Dm644 packaging/appimage/driveclub-recomp.desktop \
      $out/share/applications/driveclub-recomp.desktop
    install -Dm644 packaging/appimage/driveclub-recomp.png \
      $out/share/icons/hicolor/256x256/apps/driveclub-recomp.png
    install -Dm644 packaging/release/THIRD_PARTY_NOTICES.txt \
      $out/share/doc/driveclub-recomp/THIRD_PARTY_NOTICES.txt
    install -Dm644 README.md $out/share/doc/driveclub-recomp/README.md
    runHook postInstall
  '';

  # Debug sections only (the default): libbbgpu resolves the probe's runtime_*/guest_cpu_*
  # exports through the dynamic symbol table
  stripDebugList = [ appdir ];

  meta = {
    description = "Native Linux recompilation of DriveClub (PS4); needs the user's own game dump";
    homepage = "https://github.com/OverkillLabs3/driveclub-recomp";
    license = lib.licenses.gpl2Plus;
    platforms = [ "x86_64-linux" ];
    mainProgram = "driveclub-recomp";
  };
}
