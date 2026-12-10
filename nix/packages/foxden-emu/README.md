# foxden-emu

In-browser retro game player for nasweb. jsindex shows a Play button on ROMs
(`foxden-jsindex/src/roms.ts` decides which files and which system), and this
package serves the player at `/_jsindex-static/emu/?system=<id>&rom=<path>`
(`foxDen.services.nasweb.emulator.enable`).

- `www/`: the player page (`play.js` maps a system to its core).
- `nostalgist.js`: [Nostalgist.js](https://nostalgist.js.org) (MIT), which runs
  RetroArch's Emscripten build of a libretro core.
- `cores/`: those builds, from
  [retroarch-emscripten-build](https://github.com/arianrhodsandlot/retroarch-emscripten-build).
  Every core is fetched with a pinned hash; nothing is loaded off-site at runtime.

Battery saves and save states stay in the browser (IndexedDB), keyed by the
ROM's SHA-1.

## Updating

Bump `nostalgistVersion` / `retroarchBuildVersion` in `package.nix` and refresh
the hashes (`nix store prefetch-file <url>`). Nostalgist's core loading is
replaced by `resolveCoreJs`/`resolveCoreWasm` in `play.js`; check its changelog
for changes to those.

## Adding a system

1. The core must exist in retroarch-emscripten-build: add it to `cores` in
   `package.nix`.
2. Add the system to `SYSTEMS` in `www/play.js`.
3. Add its extensions and directory names to `foxden-jsindex/src/roms.ts`.

Systems that need a BIOS (Lynx, ColecoVision, Sega CD, ...) are not wired up yet.
