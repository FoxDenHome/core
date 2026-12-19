# The UI is TypeScript (web/), bundled into internal/web/static/app.js, which pfox
# embeds. It needs tsc and esbuild on PATH:
#   nix shell nixpkgs#typescript nixpkgs#esbuild
.PHONY: all web build test clean

all: build

web:
	tsc -p web
	esbuild web/src/app.ts --bundle --format=iife --target=es2022 --minify --outfile=internal/web/static/app.js

build: web
	CGO_ENABLED=0 go build -ldflags="-s -w" -trimpath -o bin/ ./cmd/...

# Set SHARKD to Wireshark's sharkd to include the end-to-end session test
test: web
	go vet ./...
	go test ./...

clean:
	rm -rf bin internal/web/static/app.js
