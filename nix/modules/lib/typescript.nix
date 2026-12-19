# Our own scripts that run outside a browser bundle (nginx njs, Plasma's desktop
# scripting, Emscripten --post-js, …) are TypeScript: tsc type-checks them, and esbuild
# strips the types into one JavaScript file. esbuild leaves the code's shape alone (a
# script stays a script, with no wrapper, and an ES module keeps its exports) and, given
# no tsconfig, adds no "use strict" either.
#
#   foxDenLib.typescript.mkScript {
#     inherit pkgs;
#     name = "shortener.js";
#     root = ../../..;                  # a directory holding everything below
#     files = [ ./. ../../../files/typescript ];
#     project = "modules/nixos/services/circuitjs";   # has the tsconfig.json, relative to root
#     entry = "modules/nixos/services/circuitjs/shortener.ts";
#   }
{ ... }:
{
  mkScript =
    {
      pkgs,
      name,
      root,
      files,
      project,
      entry,
      # Syntax esbuild may emit; it fails rather than emit anything newer
      target ? "es2022",
    }:
    let
      src = pkgs.lib.fileset.toSource {
        inherit root;
        fileset = pkgs.lib.fileset.unions files;
      };
    in
    pkgs.runCommand name
      {
        nativeBuildInputs = [
          pkgs.typescript
          pkgs.esbuild
        ];
      }
      ''
        export HOME="$TMPDIR"
        tsc -p ${src}/${project}
        esbuild ${src}/${entry} --tsconfig-raw={} --target=${target} --log-level=warning --outfile=$out
      '';
}
