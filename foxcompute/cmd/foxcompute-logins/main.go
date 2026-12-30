// foxcompute-logins makes and removes the logins of the claims on this machine.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/FoxDenHome/core/foxcompute/internal/logins"
)

func main() {
	var cfg logins.Config
	flag.IntVar(&cfg.Slots, "slots", 0, "how many logins there can be")
	flag.IntVar(&cfg.Port, "port", 2300, "slot N listens on this port plus N")
	flag.StringVar(&cfg.User, "user", "foxcompute-", "slot N's user is this followed by N")
	flag.StringVar(&cfg.Dir, "dir", "", "directory for the homes")
	flag.StringVar(&cfg.RunDir, "run-dir", "/run/foxcompute-logins", "directory for keys and the status")
	flag.StringVar(&cfg.Orders, "orders", "/run/foxcompute-agent/orders.json", "file the agent writes")
	flag.StringVar(&cfg.SSHD, "sshd", "", "path of sshd")
	flag.StringVar(&cfg.Path, "path", "", "PATH in the logins")
	flag.Func("property", "another systemd property for the claims' units; can be repeated", func(p string) error {
		cfg.Properties = append(cfg.Properties, p)
		return nil
	})
	flag.StringVar(&cfg.Pasta, "pasta", "", "path of pasta, for untrusted claims")
	flag.StringVar(&cfg.SocketProxy, "socket-proxy", "", "path of systemd-socket-proxyd, for untrusted claims")
	checkBlocked := flag.Bool("check-blocked", false, "only check that this process can't reach the host's localhost")
	endAll := flag.Bool("end-all", false, "end all claims, delete what they have, and exit; for uninstalling")
	groups := flag.String("gpu-groups", "", "comma-separated groups for claims of a GPU")
	flag.Parse()
	if *checkBlocked {
		if err := logins.CheckBlocked(); err != nil {
			slog.Error("untrusted claims", "err", err)
			os.Exit(1)
		}
		return
	}
	cfg.Status = cfg.RunDir + "/status.json"
	if *groups != "" {
		cfg.GPUGroups = strings.Split(*groups, ",")
	}
	if *endAll {
		if err := logins.New(cfg).EndAll(); err != nil {
			slog.Error("ending the claims", "err", err)
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := logins.New(cfg).Run(ctx); err != nil {
		slog.Error("logins", "err", err)
		os.Exit(1)
	}
}
