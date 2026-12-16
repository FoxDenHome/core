.PHONY: all build test clean

all: build

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -trimpath -o bin/foxIngress ./cmd/foxIngress

test:
	go vet ./...
	go test -race ./...

clean:
	rm -rf bin
