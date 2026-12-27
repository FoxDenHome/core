# Builds on our hosts don't run the packages' tests (checkPhase, installCheckPhase, pytest, ...).
#
# doCheck = false would do that too, but it's part of a derivation's hash: turning it off for all of
# nixpkgs would change every store path, so nothing would come from cache.nixos.org anymore. So this
# happens outside of the derivation: Nix runs the hook before each build, which mounts a copy of the
# derivation's stdenv over the original in the sandbox, whose runPhase skips the test phases.
#
# foxden-install (installer/) builds into the new system's store, below /mnt: there the paths the hook
# gets are relative to FOXDEN_STORE_ROOT, which it sets.
#
# Derivations that are only there to run tests set foxdenKeepTests = true. The daemon CI builds
# through (services/forgejo/runner.nix) doesn't have the hook.
{
  config,
  lib,
  pkgs,
  ...
}:
let
  # Appended to stdenv's setup
  skipScript = pkgs.writeText "skip-tests.sh" ''

    if [ -z "''${foxdenKeepTests-}" ] && declare -F runPhase >/dev/null; then
        _runPhaseOrig=$(declare -f runPhase)
        eval "_runPhaseWithTests''${_runPhaseOrig#runPhase}"
        unset -v _runPhaseOrig
        runPhase() {
            case "$*" in
                # Python's, Lua's, Neovim's, ... have their own phases, like pytestCheckPhase
                *[cC]heckPhase | *CheckHook)
                    echo "Skipping $* (foxDen.nix.skipTests)"
                    return 0
                    ;;
            esac
            _runPhaseWithTests "$@"
        }
    fi
  '';

  # A hook that fails fails the build, so whatever goes wrong here means running the tests instead
  hook = pkgs.writeShellScript "nix-skip-tests-hook" ''
    PATH=${
      lib.makeBinPath [
        pkgs.coreutils
        pkgs.gnugrep
      ]
    }
    umask 022

    root="''${FOXDEN_STORE_ROOT-}"

    # The .drv has it as ("stdenv","/nix/store/...") or, with structured attrs, in escaped JSON
    stdenv="$(grep -aoE '\("stdenv","/nix/store/[^"]+"|\\"stdenv\\":\\"/nix/store/[^"\\]+' "$root$1" 2>/dev/null \
      | grep -aoE '/nix/store/[^"]+' | head -n1)"
    [ -n "$stdenv" ] && [ -f "$root$stdenv/setup" ] || exit 0

    # By skipScript, so a change to it doesn't use the old copies
    dir=/run/nix-skip-tests/${builtins.hashString "sha256" (toString skipScript)}
    copy="$dir/''${stdenv##*/}"
    if [ ! -d "$copy" ]; then
      mkdir -p "$dir" || exit 0
      tmp="$(mktemp -d "$dir/.tmp.XXXXXXXX")" || exit 0
      cp -r "$root$stdenv" "$tmp/stdenv" \
        && chmod -R u+w "$tmp/stdenv" \
        && cat ${skipScript} >> "$tmp/stdenv/setup" \
        && mv -T "$tmp/stdenv" "$copy" 2>/dev/null # Fails if another build was faster
      rm -rf "$tmp"
      [ -d "$copy" ] || exit 0
    fi

    # Nix adds the inputs, the stdenv among them, after this and would replace an entry with the same
    # path. With the slash it's another one, which sorts (and so gets mounted) right after it.
    printf 'extra-sandbox-paths\n%s/=%s\n\n' "$stdenv" "$copy"
  '';
in
{
  options.foxDen.nix = {
    skipTests = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = "Don't run the packages' tests when this host builds them.";
    };
    skipTestsHook = lib.mkOption {
      type = lib.types.package;
      readOnly = true;
      # Without skipTests one that does nothing, so nixos-update always has one to use
      default = if config.foxDen.nix.skipTests then hook else pkgs.writeShellScript "nix-no-hook" "";
      description = "The pre-build-hook, which nixos-update (maintenance.nix) builds a new revision with.";
    };
  };

  config = lib.mkIf config.foxDen.nix.skipTests {
    nix.settings.pre-build-hook = "${config.foxDen.nix.skipTestsHook}";
  };
}
