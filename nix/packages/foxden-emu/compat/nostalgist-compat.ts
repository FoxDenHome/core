// Linked into every core with --post-js (libretro.nix), so it runs at the end of the
// module factory, once the runtime is up and before main. Nostalgist 0.23 gets at these
// by patching the MODULARIZE output of the older Emscripten (3.1.x) that libretro's
// buildbot uses; the Emscripten in nixpkgs no longer emits the code it patches, so hand
// them over on Module instead (Nostalgist spreads Module into the object it reads).
Module['JSEvents'] = JSEvents;
Module['exit'] = _emscripten_force_exit;
// Emscripten stopped setting this alias in 4.0.9; Nostalgist sizes the canvas with it
Module['setCanvasSize'] = (width: number, height: number, noUpdates?: boolean) => Browser.setCanvasSize(width, height, noUpdates);
// Nostalgist waits for the run dependencies (the wasm) to be met, which newer Emscripten
// no longer reports for the wasm: by the time this runs, they are
Module['monitorRunDependencies']?.(0);
