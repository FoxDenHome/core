// foxden-upsguard powers UniFi consoles (the NVR) off when ups-rack runs low, through UniFi OS's own UPS shutdown API. See
// "UPS shutdown" in dashboard/README.md.
//
// Afterwards it turns the NVR back on through its PDU outlet.
//
// Without a command it watches the UPS. The commands pair, test (a dry run),
// outlet (shows the PDU outlet, switches nothing) and unpair take the name of a
// console.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/dashboard/internal/upsguard"
)

type config struct {
	// Listen serves /metrics.
	Listen string `json:"listen"`
	UPS    struct {
		// Address is an IP address, so that DNS isn't needed.
		Address   string `json:"address"`
		MAC       string `json:"mac"`
		Community string `json:"community"`
	} `json:"ups"`
	CoordinatorMAC string              `json:"coordinator_mac"`
	Poll           upsguard.Duration   `json:"poll"`
	Ping           upsguard.Duration   `json:"ping"`
	Confirm        int                 `json:"confirm"`
	Consoles       []*upsguard.Console `json:"consoles"`
	// Restore is for the consoles that have an outlet.
	Restore struct {
		Controller *upsguard.Controller `json:"controller"`
		After      upsguard.Duration    `json:"after"`
		MinCharge  int                  `json:"min_charge"`
		StateFile  string               `json:"state_file"`
	} `json:"restore"`
}

func load(path string) (*config, *upsguard.Client, error) {
	cfg := &config{
		Poll:    upsguard.Duration(10 * time.Second),
		Ping:    upsguard.Duration(5 * time.Minute),
		Confirm: 3,
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	if cfg.Listen == "" || cfg.UPS.Address == "" || len(cfg.Consoles) == 0 || cfg.Poll <= 0 || cfg.Ping <= 0 || cfg.Confirm < 1 {
		return nil, nil, errors.New("listen, ups.address and consoles must be set, poll, ping and confirm positive")
	}
	client := &upsguard.Client{}
	if client.UPSMAC, err = upsguard.NormalizeMAC(cfg.UPS.MAC); err != nil {
		return nil, nil, err
	}
	if client.CoordinatorMAC, err = upsguard.NormalizeMAC(cfg.CoordinatorMAC); err != nil {
		return nil, nil, err
	}
	for _, con := range cfg.Consoles {
		if con.Name == "" || con.URL == "" || con.Address == "" || con.Runtime <= 0 {
			return nil, nil, fmt.Errorf("console %q: name, url, address and runtime must be set", con.Name)
		}
		if con.Token = os.Getenv(con.TokenEnv); con.Token == "" {
			return nil, nil, fmt.Errorf("console %s: $%s is empty", con.Name, con.TokenEnv)
		}
	}
	for _, con := range cfg.Consoles {
		if con.Outlet == nil {
			continue
		}
		r := &cfg.Restore
		if con.Outlet.Index < 1 || con.Outlet.MAC == "" || con.Outlet.OffWatts <= 0 {
			return nil, nil, fmt.Errorf("console %s: the outlet's mac, index and off_watts must be set", con.Name)
		}
		if r.Controller == nil || r.Controller.URL == "" || r.Controller.Address == "" || r.After <= 0 || r.StateFile == "" {
			return nil, nil, errors.New("outlets need restore.controller, after and state_file")
		}
		if r.Controller.Site == "" {
			r.Controller.Site = "default"
		}
		// Without these it still shuts down, which matters more
		r.Controller.Username, r.Controller.Password = os.Getenv("UNIFI_USERNAME"), os.Getenv("UNIFI_PASSWORD")
	}
	return cfg, client, nil
}

func prompt(in *bufio.Reader, label string, hide bool) (string, error) {
	fmt.Fprint(os.Stderr, label+": ")
	if hide {
		stty := func(arg string) error {
			cmd := exec.Command("stty", arg)
			cmd.Stdin = os.Stdin
			return cmd.Run()
		}
		if err := stty("-echo"); err != nil {
			return "", fmt.Errorf("can't hide the password (is this a terminal?): %w", err)
		}
		defer func() {
			_ = stty("echo")
			fmt.Fprintln(os.Stderr)
		}()
	}
	line, err := in.ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}

func command(ctx context.Context, cfg *config, client *upsguard.Client, verb, name string) error {
	var con *upsguard.Console
	for _, c := range cfg.Consoles {
		if c.Name == name {
			con = c
		}
	}
	if con == nil {
		return fmt.Errorf("no console %q in the config", name)
	}
	switch verb {
	case "pair":
		in := bufio.NewReader(os.Stdin)
		username, err := prompt(in, "Username of the owner of "+name, false)
		if err != nil {
			return err
		}
		password, err := prompt(in, "Password", true)
		if err != nil {
			return err
		}
		if err := client.Pair(ctx, con, username, password); err != nil {
			return err
		}
		return client.Ping(ctx, con)
	case "test":
		return client.Shutdown(ctx, con, true)
	case "outlet":
		if con.Outlet == nil {
			return fmt.Errorf("%s has no outlet in the config", name)
		}
		out, err := cfg.Restore.Controller.Outlet(ctx, con.Outlet)
		if err != nil {
			return err
		}
		fmt.Printf("outlet %d (%s): on: %t, %.1f W (counts as off up to %.0f W)\n", con.Outlet.Index, out.Name, out.On, out.Watts, con.Outlet.OffWatts)
		return nil
	case "unpair":
		return client.Unpair(ctx, con)
	}
	return fmt.Errorf("unknown command %q", verb)
}

func main() {
	path := flag.String("config", os.Getenv("CONFIG_FILE"), "path to the config")
	check := flag.Bool("check", false, "validate the config and exit")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: %s [flags] [pair|test|outlet|unpair CONSOLE]\n", os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()

	cfg, client, err := load(*path)
	if err != nil {
		log.Fatal(err)
	}
	if *check {
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch flag.NArg() {
	case 0:
	case 2:
		if err := command(ctx, cfg, client, flag.Arg(0), flag.Arg(1)); err != nil {
			log.Fatal(err)
		}
		fmt.Println("OK")
		return
	default:
		flag.Usage()
		os.Exit(2)
	}

	guard := &upsguard.Guard{
		Read: func(ctx context.Context) (upsguard.Reading, error) {
			return upsguard.ReadUPS(ctx, cfg.UPS.Address, cfg.UPS.Community)
		},
		Remote:   client,
		Consoles: cfg.Consoles,
		Poll:     time.Duration(cfg.Poll),
		Ping:     time.Duration(cfg.Ping),
		Confirm:  cfg.Confirm,
	}
	if cfg.Restore.Controller != nil {
		guard.Restorer = &upsguard.Restorer{
			Consoles:  cfg.Consoles,
			Power:     cfg.Restore.Controller,
			Answers:   upsguard.Answers,
			Path:      cfg.Restore.StateFile,
			After:     time.Duration(cfg.Restore.After),
			MinCharge: cfg.Restore.MinCharge,
		}
		if err := guard.Restorer.Load(); err != nil {
			log.Printf("can't tell which consoles were shut down: %v", err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_ = guard.WriteMetrics(w)
	})
	srv := &http.Server{Addr: cfg.Listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		// Watching the UPS matters more than the metrics
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Printf("metrics: %v", err)
		}
	}()
	guard.Run(ctx)
	_ = srv.Close()
}
