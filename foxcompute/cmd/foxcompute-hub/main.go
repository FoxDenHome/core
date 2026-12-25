// foxcompute-hub knows our machines, coordinates the agents that work on them,
// and rents more once a person has approved it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"net/smtp"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/hub"
	"github.com/FoxDenHome/core/foxcompute/internal/kanidm"
	"github.com/FoxDenHome/core/foxcompute/internal/market"
)

type config struct {
	// Admin is for people, behind the login; Machine for agents, with tokens.
	ListenAdmin   string `json:"listen_admin"`
	ListenMachine string `json:"listen_machine"`
	PublicURL     string `json:"public_url"`
	StateFile     string `json:"state_file"`
	// What our own machines report with
	AgentTokenFile string     `json:"agent_token_file"`
	AgentDir       string     `json:"agent_dir"`
	Limits         hub.Limits `json:"limits"`
	Nix            hub.Nix    `json:"nix"`
	// SSH keys on rented servers: those of these people, from Kanidm
	KanidmURL string   `json:"kanidm_url"`
	SSHUsers  []string `json:"ssh_users"`
	Mail      struct {
		Server string `json:"server"`
		From   string `json:"from"`
		To     string `json:"to"`
	} `json:"mail"`
}

func main() {
	path := flag.String("config", "", "config file (JSON)")
	flag.Parse()
	if err := run(*path); err != nil {
		slog.Error("stopping", "err", err)
		os.Exit(1)
	}
}

func run(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var cfg config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return err
	}
	agentToken, err := os.ReadFile(cfg.AgentTokenFile)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	kani := kanidm.Client{URL: cfg.KanidmURL, HTTP: &http.Client{Timeout: 15 * time.Second}}
	hubCfg := hub.Config{
		StateFile:  cfg.StateFile,
		PublicURL:  cfg.PublicURL,
		AgentToken: strings.TrimSpace(string(agentToken)),
		Limits:     cfg.Limits,
		Nix:        cfg.Nix,
		Market: &market.Market{Providers: []market.Provider{
			market.NewHetzner(strings.TrimSpace(os.Getenv("HETZNER_ROBOT_USER")), strings.TrimSpace(os.Getenv("HETZNER_ROBOT_PASSWORD"))),
			market.NewVultr(strings.TrimSpace(os.Getenv("VULTR_API_KEY"))),
		}},
		SSHKeys: func() ([]string, error) {
			var out []string
			for _, u := range cfg.SSHUsers {
				keys, err := kani.SSHKeys(ctx, u)
				if err != nil {
					return nil, err
				}
				for _, k := range keys {
					out = append(out, k.Key)
				}
			}
			return out, nil
		},
	}
	if cfg.Mail.Server != "" {
		hubCfg.Notify = func(subject, body string) {
			if err := sendMail(cfg.Mail.Server, cfg.Mail.From, cfg.Mail.To, subject, body); err != nil {
				slog.Error("sending mail", "err", err)
			}
		}
	}
	h, err := hub.New(hubCfg)
	if err != nil {
		return err
	}
	defer h.Close()

	go every(ctx, 5*time.Second, h.Tick)
	go every(ctx, 5*time.Minute, h.Save)
	go h.RefreshKeys()
	go every(ctx, 10*time.Minute, h.RefreshKeys)
	go every(ctx, 30*time.Second, func() {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		h.Work(ctx)
	})

	servers := []*http.Server{
		hub.NewServer(cfg.ListenAdmin, h.AdminHandler()),
		hub.NewServer(cfg.ListenMachine, h.MachineHandler(cfg.AgentDir)),
	}
	failed := make(chan error, len(servers))
	for _, s := range servers {
		go func() { failed <- s.ListenAndServe() }()
	}
	select {
	case err = <-failed:
	case <-ctx.Done():
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(ctx)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func every(ctx context.Context, d time.Duration, f func()) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f()
		}
	}
}

func sendMail(server, from, to, subject, body string) error {
	// Agents write part of the subject
	subject = strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return ' '
		}
		return r
	}, subject)
	msg := "From: foxcompute <" + from + ">\r\nTo: " + to + "\r\nSubject: " + subject +
		"\r\nDate: " + time.Now().Format(time.RFC1123Z) +
		"\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
		strings.ReplaceAll(body, "\n", "\r\n")
	return smtp.SendMail(server, nil, from, []string{to}, []byte(msg))
}
