# foxden-emu

In-browser retro game player for nasweb. foxindex shows a Play button on ROMs
(`foxindex/crates/foxindex-core/src/roms.rs` decides which files and which system), and this
package serves the player at `/_jsindex-static/emu/?system=<id>&rom=<path>`
(`foxDen.services.nasweb.emulator.enable`).

- `www/`: the player page; `src/`: its scripts in TypeScript (`play.ts` maps a system to its core), which tsc type-checks against Nostalgist's own declarations and emits next to the page.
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

- `compat/nostalgist-compat.ts` (`--post-js`, its types stripped by esbuild) hands
  Nostalgist what it gets out of the older output (`JSEvents`, `exit`,
  `setCanvasSize`, the run-dependency signal).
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
  core loading is replaced by `resolveCoreJs`/`resolveCoreWasm` in `src/play.ts`, and
  `nostalgist-compat.ts` stands in for its patching of the core's JS; check its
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
2. Add the system to `SYSTEMS` in `src/play.ts`.
3. Add its extensions and directory names to `foxindex/crates/foxindex-core/src/roms.rs`.
4. If it needs a BIOS, add it to `BIOS` in `src/content.ts` and to `BIOS_SYSTEMS`
   in `roms.ts`.

## BIOS files and CD images

Sega CD, PC Engine CD, Famicom Disk System and ColecoVision need a BIOS (the Amiga
its Kickstart: see below); Lynx
uses one if it is there. Put it into a `BIOS` folder in the system's folder
(`/games/Roms/MegaCD/BIOS/`), or in any folder above the games: foxindex links
the nearest one (`&bios=`), and the player reads its listing. The core's own
name (`bios_CD_U.bin`, `syscard3.pce`, `disksys.rom`, `lynxboot.img`,
`colecovision.rom`) and the usual dump names (No-Intro's `Sega CD 2 (USA)
(v2.00).bin`, `us_scd2_9306.bin`, ...) both work: see `BIOS` in
`src/content.ts`. Sega CD needs the BIOS of the game's region (from its name;
USA if it doesn't say). If it is missing, the player says which file to put
where.

CD games (Sega CD, PC Engine CD) play from a `.cue` (the player fetches the
tracks it names from the same folder), a `.chd`, or a zip of either, which the
player unpacks itself (stored or deflated, no zip64). Only those get a Play
link, not the track `.bin`s. The whole image is loaded into memory, so a CD
takes as much RAM as its size. Sega CD in-game saves (backup RAM) are only
written when the core shuts down, which never happens in a browser: use save
states.

## Amiga

PUAE (`puae`) plays floppy images: `.adf`, `.adz`, `.dms` and `.ipf`, also zipped
(No-Intro's sets: a zip per game, holding its disks). It picks the model
from tags in the file name as PUAE's Automatic model does: an A500 with Kickstart
1.3 unless the name says otherwise (`AGA` or `(A1200)`: an A1200 with 3.1, `ECS` or
`(A600)`: an A600 with 3.1, `(A500+)`: 2.04).

- Kickstart ROMs are found by content (SHA-1, from PUAE's ROM table), whatever they
  are called. The player looks in the BIOS folder foxindex passes, the folder above
  it (the system folder, `/games/Roms/Amiga/`) and the game's own folder, and
  downloads every file there that may be one (`*.rom`, `kick*`, ...). Encrypted
  Amiga Forever ROMs (`rom.key`) aren't read. Without the A1200's 3.1 (40.068), AGA
  games get the A600's (40.063).
- Games on several disks (`(Disk 1 of 3)`, `_Disk1`): foxindex only links disk 1,
  and the player loads every disk of the set from its folder (or every disk in the
  zip) into an m3u. PUAE puts
  up to four into drives DF0-DF3 (Floppy MultiDrive), and the toolbar's disk menu
  swaps the disk in DF0.
- Input: RetroArch keeps keys bound to the RetroPad from the core, so for the Amiga
  only the joystick (arrow keys, fire on Right Ctrl and Right Alt) and keys the
  Amiga lacks are bound (`SYSTEMS.amiga.retroarch` in `src/play.ts`), and the player's
  own keys are off. The mouse is the Amiga's.
- IPF images (SPS dumps of the original disks, copy protection included) are read
  by `puae-ipf/caps.c`, a port to C of MAME's IPF decoder (`ipf_dsk.cpp`,
  BSD-3-Clause, Olivier Galibert), in place of PUAE's glue for the SPS decoder
  library (capsimg), whose licence doesn't allow linking it into PUAE (GPL) and
  serving the result. It hands PUAE each track's cells, their timing on
  copy-protected tracks and the write splice; weak bits read differently on every
  revolution. Originals load as slowly as they did (a minute or more at 300 RPM):
  their loaders and protections may not survive a faster drive.
- Not supported: hard drive images, WHDLoad and CDs. Changes the game writes to
  its disks (high scores, saved games) are lost when the page closes: use save
  states.
- PUAE's own stubs for features it doesn't build disagree with the real functions'
  signatures, which the link check catches: `patches/puae-signatures.patch`.

Build one core with
`nix build .#nixosConfigurations.<host>.pkgs.foxden-emu.cores.<core>`.
