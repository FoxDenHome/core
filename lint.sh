#!/usr/bin/env bash
# Lints and type-checks all of our own Python, TypeScript and shell scripts, and the small
# Go and Rust packages that have no workflow of their own, as CI does
# (.forgejo/workflows/lint.yml). Needs uv and nix. Run it from anywhere.
#
#   ./lint.sh            everything
#   ./lint.sh python     ruff + mypy --strict
#   ./lint.sh typescript oxlint, the tsconfig flags, no committed JavaScript
#   ./lint.sh shell      shellcheck
#   ./lint.sh packages   gofmt on all Go; golangci-lint, rustfmt and clippy on nix/packages
set -euo pipefail
cd "$(dirname "$0")"
root=$PWD

RUFF=ruff@0.17.6
MYPY=mypy@2.5.0
# The ESPHome islandfox runs (nixpkgs' esphome), for the components' imports
ESPHOME=esphome==2026.11.3

failed=0
run() {
	echo "== $1"
	shift
	if ! "$@"; then
		echo "!! failed"
		failed=1
	fi
}

# The Python projects with their own module trees, each checked from its directory.
# Every other tracked .py (scripts in nix/, tools, …) is checked on its own below, so a
# new script is covered without being listed here.
mypy_projects() {
	run "mypy dns" sh -c "cd dns && uvx $MYPY --config-file '$root/mypy.ini' ."
	run "mypy cdn" sh -c "cd cdn && uvx $MYPY --config-file '$root/mypy.ini' ."
	run "mypy unifi" sh -c "cd unifi && uvx $MYPY --config-file '$root/mypy.ini' ."
	run "mypy mediashrink" sh -c "cd mediashrink && uvx $MYPY --config-file '$root/mypy.ini' ."
	run "mypy gitbackup" sh -c "cd gitbackup && uv run --frozen --with ${MYPY/@/==} mypy --config-file '$root/mypy.ini' gitbackup"
	run "mypy nvfw-mirror" sh -c "cd nvfw-mirror && uv run --frozen --with ${MYPY/@/==} mypy --config-file '$root/mypy.ini' src tests"
	run "mypy esphome components" sh -c "cd homeassistant/esphome && uvx --with $ESPHOME $MYPY --config-file '$root/mypy.ini' components"
}

mypy_scripts() {
	local scripts=()
	mapfile -t scripts < <(git ls-files '*.py' | grep -vE '^(dns|cdn|unifi|mediashrink|gitbackup|nvfw-mirror|homeassistant/esphome)/')
	# Each on its own: scripts don't share a module namespace
	local f
	for f in "${scripts[@]}"; do
		run "mypy $f" uvx \
			--with numpy --with pillow --with fonttools --with cryptography --with types-ldap3 \
			$MYPY --config-file "$root/mypy.ini" "$f"
	done
}

lint_python() {
	run "ruff" uvx "$RUFF" check
	mypy_projects
	mypy_scripts
}

# Our own code is TypeScript; tsc and esbuild make the JavaScript at build time.
# Vendored upstream code is exempt.
# shellcheck disable=SC2329 # through run
no_javascript() {
	local js
	js=$(git ls-files '*.js' '*.mjs' '*.cjs' '*.jsx' | grep -vE '^tinyden/\.deps/' || true)
	if [ -n "$js" ]; then
		echo "Committed JavaScript (write TypeScript instead):"
		echo "$js"
		return 1
	fi
}

lint_typescript() {
	run "oxlint" nix run --inputs-from ./nix 'nixpkgs#oxlint' -- --deny-warnings
	run "tsconfig flags" uv run --no-project --python ">=3.12" lint/tsconfigs.py
	run "no JavaScript" no_javascript
}

# Every tracked shell script, by extension or shebang. foxindex/auto is ngx-rust's.
lint_shell() {
	local scripts
	mapfile -t scripts < <(
		{
			git ls-files '*.sh'
			git grep -lIE --max-count=1 '^#!.*[/ ](ba)?sh( |$)' -- ':!*.nix' ':!*.md' ':!*.yml' ':!*.py' |
				while read -r f; do
					if head -n1 "$f" | grep -qE '^#!.*[/ ](ba)?sh( |$)'; then echo "$f"; fi
				done
		} | grep -v '^foxindex/auto/' | sort -u
	)
	run "shellcheck (${#scripts[@]} scripts)" nix run --inputs-from ./nix 'nixpkgs#shellcheck' -- "${scripts[@]}"
}

# shellcheck disable=SC2329 # through run
gofmt_all() {
	local files
	files=$(git ls-files '*.go' | xargs nix shell --inputs-from ./nix 'nixpkgs#go' -c gofmt -l) || return 1
	if [ -n "$files" ]; then
		echo "Not formatted with gofmt:"
		echo "$files"
		return 1
	fi
}

# gofmt covers all Go: golangci-lint doesn't check it by default
lint_packages() {
	run "gofmt" gofmt_all
	run "golangci-lint krb5-sync" nix shell --inputs-from ./nix 'nixpkgs#go' 'nixpkgs#golangci-lint' -c \
		sh -c 'cd nix/packages/krb5-sync && golangci-lint run ./...'
	local p
	for p in nginx-acme-cache-key sas3temp; do
		run "rustfmt and clippy $p" nix shell --inputs-from ./nix \
			'nixpkgs#cargo' 'nixpkgs#rustc' 'nixpkgs#clippy' 'nixpkgs#rustfmt' 'nixpkgs#gcc' -c \
			env CARGO_TARGET_DIR="${TMPDIR:-/tmp}/foxden-lint-$p" sh -c "cd nix/packages/$p &&
				cargo fmt --all --check && cargo clippy --locked --all-targets -- -D warnings"
	done
}

case "${1:-all}" in
python) lint_python ;;
typescript) lint_typescript ;;
shell) lint_shell ;;
packages) lint_packages ;;
all)
	lint_python
	lint_typescript
	lint_shell
	lint_packages
	;;
*)
	echo "usage: $0 [python|typescript|shell|packages|all]" >&2
	exit 2
	;;
esac

exit "$failed"
