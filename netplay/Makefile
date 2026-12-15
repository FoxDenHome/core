.PHONY: all build test run clean

all: build

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -trimpath -o bin/foxden-netplay ./cmd/foxden-netplay

test:
	go vet ./...
	go test ./...

# Signaling on ws://127.0.0.1:3536/GAME/ROOM, STUN on 127.0.0.1:3478
run: build
	bin/foxden-netplay -stun 127.0.0.1:3478

clean:
	rm -rf bin
