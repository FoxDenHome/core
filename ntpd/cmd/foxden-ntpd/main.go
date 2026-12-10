// foxden-ntpd serves the system clock over NTP on the addresses in its
// config, while checking it against upstream servers. On the UniFi console
// (nix/modules/lib/udm.nix) systemd-timesyncd keeps the clock and this hands
// it out on every VLAN's gateway address, which DHCP gives as NTP server.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/ntpd/internal/ntp"
)

type duration time.Duration

func (d *duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	*d = duration(v)
	return err
}

type config struct {
	// host:port to answer on, e.g. "10.2.0.1:123", "[fd2c:f4cb:63be:2::1]:123"
	Listen []string `json:"listen"`
	// Checked in order; the first that answers and agrees with the clock counts
	Upstreams []string `json:"upstreams"`
	Poll      duration `json:"poll"`
	MaxOffset duration `json:"max_offset"`
	MaxAge    duration `json:"max_age"`
}

func load(path string) (*config, error) {
	cfg := &config{
		Poll:      duration(64 * time.Second),
		MaxOffset: duration(100 * time.Millisecond),
		MaxAge:    duration(10 * time.Minute),
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(cfg.Listen) == 0 || len(cfg.Upstreams) == 0 {
		return nil, errors.New("listen and upstreams must not be empty")
	}
	return cfg, nil
}

func main() {
	path := flag.String("config", os.Getenv("CONFIG_FILE"), "path to the config")
	check := flag.Bool("check", false, "validate the config and exit")
	flag.Parse()

	cfg, err := load(*path)
	if err != nil {
		log.Fatal(err)
	}
	if *check {
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mon := &ntp.Monitor{
		Upstreams:    cfg.Upstreams,
		Poll:         time.Duration(cfg.Poll),
		Timeout:      2 * time.Second,
		MaxOffset:    time.Duration(cfg.MaxOffset),
		MaxAge:       time.Duration(cfg.MaxAge),
		KernelSynced: ntp.KernelSynced,
	}
	// Know the clock's state before the first answer
	mon.Check(ctx)

	var wg sync.WaitGroup
	for _, addr := range cfg.Listen {
		conn, err := ntp.Listen(ctx, addr)
		if err != nil {
			log.Fatalf("listen %s: %v", addr, err)
		}
		wg.Go(func() {
			if err := ntp.Serve(ctx, conn, mon.Status); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("%s: %v", addr, err)
			}
		})
	}
	log.Printf("listening on %v", cfg.Listen)
	mon.Run(ctx)
	wg.Wait()
}
