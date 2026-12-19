# The credentials page's script is TypeScript (web/), bundled into
# pkg/oauth/static/credentials.js, which the server embeds. It needs tsc and
# esbuild on PATH:
#   nix shell nixpkgs#typescript nixpkgs#esbuild
.PHONY: all web build test clean

all: build

web:
	tsc -p web
	esbuild web/src/credentials.ts --bundle --format=iife --target=es2022 --minify --outfile=pkg/oauth/static/credentials.js

build: web
	CGO_ENABLED=0 go build -ldflags="-s -w" -trimpath -o bin/ ./cmd/...

test: web
	go vet ./...
	go test ./...

clean:
	rm -rf bin pkg/oauth/static/credentials.js
