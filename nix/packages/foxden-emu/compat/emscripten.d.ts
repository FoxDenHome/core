// What nostalgist-compat.ts sees as a --post-js inside the Emscripten module factory:
// the module object and the runtime's own (unexported) helpers.

interface EmscriptenModule {
  [key: string]: unknown;
  // Called with the number of run dependencies still pending
  monitorRunDependencies?: (left: number) => void;
}

declare const Module: EmscriptenModule;
// Emscripten's registry of HTML5 event handlers (library_html5.js)
declare const JSEvents: object;
declare const Browser: {
  setCanvasSize(width: number, height: number, noUpdates?: boolean): void;
};
declare function _emscripten_force_exit(status: number): never;
