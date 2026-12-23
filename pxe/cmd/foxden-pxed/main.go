// foxden-pxed serves the network boot image: iPXE over TFTP for the firmware,
// and everything iPXE fetches over HTTP. It runs on the UniFi console
// (nix/modules/lib/udm.nix); deploy.sh puts the image there.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/pxe/internal/store"
	"github.com/FoxDenHome/core/pxe/internal/tftp"
)

type config struct {
	TFTP string `json:"tftp"`
	HTTP string `json:"http"`
	// The image's directory
	Root string `json:"root"`
}

func load(path string) (*config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &config{}
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if cfg.TFTP == "" || cfg.HTTP == "" || cfg.Root == "" {
		return nil, errors.New("tftp, http and root must not be empty")
	}
	return cfg, nil
}

func handler(dir store.Dir) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{name}", func(w http.ResponseWriter, r *http.Request) {
		f, info, err := dir.Open(r.PathValue("name"))
		if err != nil {
			log.Printf("http %s: %v", r.RemoteAddr, err)
			http.NotFound(w, r)
			return
		}
		defer func() { _ = f.Close() }()
		log.Printf("http %s: %s %s", r.RemoteAddr, r.Method, r.URL.Path)
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", info.ModTime(), f)
	})
	return mux
}

func main() {
	path := flag.String("config", os.Getenv("CONFIG_FILE"), "path to the config")
	flag.Parse()
	cfg, err := load(*path)
	if err != nil {
		log.Fatal(err)
	}
	dir := store.Dir(cfg.Root)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	addr, err := net.ResolveUDPAddr("udp", cfg.TFTP)
	if err != nil {
		log.Fatal(err)
	}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		log.Fatal(err)
	}
	web := &http.Server{Addr: cfg.HTTP, Handler: handler(dir), ReadHeaderTimeout: 10 * time.Second}

	failed := make(chan error, 2)
	go func() { failed <- (&tftp.Server{Open: dir.Open, Timeout: time.Second}).Serve(ctx, conn) }()
	go func() { failed <- web.ListenAndServe() }()
	log.Printf("serving %s on %s (TFTP) and %s (HTTP)", cfg.Root, cfg.TFTP, cfg.HTTP)

	err = <-failed
	if ctx.Err() == nil {
		log.Fatal(err)
	}
	_ = web.Close()
}
