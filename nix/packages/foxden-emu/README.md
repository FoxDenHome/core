# foxden-emu

In-browser retro game player for nasweb. jsindex shows a Play button on ROMs
(`foxden-jsindex/src/roms.ts` decides which files and which system), and this
package serves the player at `/_jsindex-static/emu/?system=<id>&rom=<path>`
(`foxDen.services.nasweb.emulator.enable`).

- `www/`: the player page (`play.js` maps a system to its core).
- `nostalgist.js`: [Nostalgist.js](https://nostalgist.js.org) (MIT), which runs
  RetroArch's Emscripten build of a libretro core.
- `cores/`: those builds, made from source here (`libretro.nix`). Nothing is
  loaded off-site at runtime.

Battery saves and save states stay in the browser (IndexedDB), keyed by the
ROM's SHA-1.

## How the cores are built

Like libretro's buildbot does for its web player (RetroArch's
`pkg/emscripten/README.md`, `dist-scripts/dist-cores.sh`), with the Emscripten
in nixpkgs, one derivation per core:

1. `retroarch`: RetroArch's objects, once (`Makefile.emscripten`, its defaults:
   no asyncify, no threads, WebGL 1/2).
2. Each core: `make platform=emscripten` (or CMake) gives a static library,
   which `Makefile.emscripten LIBRETRO=<core>` links with those objects into
   `<core>_libretro.{js,wasm}`, an ES module factory `libretro_<core>`.

Differences from the buildbot, which uses Emscripten 3.1.x:

- `nostalgist-compat.js` (`--post-js`) hands Nostalgist what it gets out of the
  older output (`JSEvents`, `exit`, `setCanvasSize`, the run-dependency signal).
- Linked with `em++`, which C++ cores need since Emscripten 6.0.6.
- The zlib port (`-sUSE_ZLIB`) and the system libraries are built once in an
  Emscripten cache derivation, so builds need no network.

A core links statically against RetroArch's copy of libretro-common, so the two
have to agree: a core that has resynced it past RetroArch's version fails to
link, or calls RetroArch with a different signature, which wasm-ld only warns
about and which traps at runtime. The build fails on those warnings. So each
core is pinned to its newest commit that links against RetroArch 1.22.2.

## Updating

- Nostalgist: bump `nostalgistVersion` in `package.nix` and its hash. Nostalgist's
  core loading is replaced by `resolveCoreJs`/`resolveCoreWasm` in `play.js`, and
  `nostalgist-compat.js` stands in for its patching of the core's JS; check its
  changelog for changes to those.
- A core: set `rev` in `package.nix` and refresh `hash` (set it to `""`, build,
  take the hash nix reports). If the build fails on libretro-common, the core
  needs a newer RetroArch.
- RetroArch: `retroarchVersion` and its hash in `libretro.nix`, then rebuild all
  cores (and check the pins above still link).

## Adding a system

1. Add its core to `cores` in `package.nix`: the libretro repo, commit and hash,
   plus `makefile`/`dir`/`makeFlags` (or `cmake`/`cmakeFlags`) as its libretro
   build needs (its `.gitlab-ci.yml` emscripten job shows how libretro builds it).
2. Add the system to `SYSTEMS` in `www/play.js`.
3. Add its extensions and directory names to `foxden-jsindex/src/roms.ts`.
4. If it needs a BIOS, add it to `BIOS` in `www/content.js` and to `BIOS_SYSTEMS`
   in `roms.ts`.

## BIOS files and CD images

Sega CD, PC Engine CD, Famicom Disk System and ColecoVision need a BIOS; Lynx
uses one if it is there. Put it into a `BIOS` folder in the system's folder
(`/games/Roms/MegaCD/BIOS/`), or in any folder above the games: jsindex links
the nearest one (`&bios=`), and the player reads its listing. The core's own
name (`bios_CD_U.bin`, `syscard3.pce`, `disksys.rom`, `lynxboot.img`,
`colecovision.rom`) and the usual dump names (No-Intro's `Sega CD 2 (USA)
(v2.00).bin`, `us_scd2_9306.bin`, ...) both work: see `BIOS` in
`www/content.js`. Sega CD needs the BIOS of the game's region (from its name;
USA if it doesn't say). If it is missing, the player says which file to put
where.

CD games (Sega CD, PC Engine CD) play from a `.cue` (the player fetches the
tracks it names from the same folder), a `.chd`, or a zip of either, which the
player unpacks itself (stored or deflated, no zip64). Only those get a Play
link, not the track `.bin`s. The whole image is loaded into memory, so a CD
takes as much RAM as its size. Sega CD in-game saves (backup RAM) are only
written when the core shuts down, which never happens in a browser: use save
states.

Build one core with
`nix build .#nixosConfigurations.<host>.pkgs.foxden-emu.cores.<core>`.
