# PlatformIO pre-script: builds the web UI's script (src/web/app.ts) into
# .pio/build/<env>/web/app.js, which src/CMakeLists.txt embeds.
#
# Not a CMake custom command: PlatformIO hands an embedded file that CMake
# generates to ninja, which then builds every component outside PlatformIO
# (and wolfSSL doesn't build that way). Type-stripped only: CI type-checks it
# with tsc.
import os
import shutil
import subprocess

# PlatformIO's construction environment, the one it hands scripts as `env`
from SCons.Script import DefaultEnvironment


def subst(var: str) -> str:
    return str(DefaultEnvironment().subst(var))


src = os.path.join(subst("$PROJECT_DIR"), "src", "web", "app.ts")
out = os.path.join(subst("$BUILD_DIR"), "web", "app.js")
esbuild = shutil.which("esbuild")
if esbuild is None:
    raise SystemExit(
        "esbuild is needed for the web UI's script (src/web/app.ts): nix shell nixpkgs#esbuild -c pio run"
    )
if not os.path.exists(out) or os.path.getmtime(out) < os.path.getmtime(src):
    os.makedirs(os.path.dirname(out), exist_ok=True)
    subprocess.run(
        [
            esbuild,
            src,
            "--format=iife",
            "--target=es2020",
            "--minify",
            "--log-level=warning",
            f"--outfile={out}",
        ],
        check=True,
    )
