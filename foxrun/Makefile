# The web game needs tsc and esbuild on PATH:
#   nix shell nixpkgs#typescript nixpkgs#esbuild
SITE := ../nix/packages/doridian-website/files

.PHONY: all build web check test dev clean

all: build web

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -trimpath -o bin/foxrun-relay ./cmd/foxrun-relay

# The website with the game built in, as nix builds it, into site/
web: check
	mkdir -p site
	cp -r $(SITE)/* site/
	esbuild web/src/main.ts --bundle --format=iife --target=es2022 --minify --sourcemap --outfile=site/runner.js

check:
	tsc -p web

test: check
	go vet ./...
	go test ./...

# The site and the relay on http://localhost:8090 (open it in two windows to race yourself)
dev: build web
	bin/foxrun-relay -listen 127.0.0.1:8090 -static site

clean:
	rm -rf bin site
