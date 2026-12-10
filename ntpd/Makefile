.PHONY: all build test clean

all: build

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -trimpath -o bin/foxden-ntpd ./cmd/foxden-ntpd

test:
	go vet ./...
	go test ./...

clean:
	rm -rf bin
