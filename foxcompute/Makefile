# The admin page is TypeScript (web/), bundled into internal/hub/static/app.js, which
# the hub embeds. It needs tsc and esbuild on PATH:
#   nix shell --inputs-from ../nix nixpkgs#typescript nixpkgs#esbuild
.PHONY: all web build test test-macos run clean

all: build

web:
	tsc -p web
	esbuild web/src/app.ts --bundle --format=iife --target=es2022 --minify --outfile=internal/hub/static/app.js

build: web
	CGO_ENABLED=0 go build -ldflags="-s -w" -trimpath -o bin/ ./cmd/...

test: web
	CGO_ENABLED=0 go vet ./...
	CGO_ENABLED=0 go test ./...

# The logins of claims on a Mac, on this one; needs root
test-macos:
	CGO_ENABLED=0 go build -trimpath -o bin/ ./cmd/foxcompute-logins
	sudo ./test-macos.sh

# Admin page on http://127.0.0.1:8180 (as "dev"), MCP and agents on :8181
run: build
	./dev.sh

clean:
	rm -rf bin internal/hub/static/app.js
