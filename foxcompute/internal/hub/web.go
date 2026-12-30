package hub

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

//go:embed static
var static embed.FS

// MachineHandler serves agents: the MCP server, the HTTP API, and the machines'
// reports. It is reachable without a login, so everything in it that isn't public
// checks a token.
func (h *Hub) MachineHandler(agentDir string) http.Handler {
	mux := http.NewServeMux()
	ops := h.operations()
	mux.Handle("/mcp", h.mcpHandler(ops))
	h.addAPI(mux, ops)
	mux.HandleFunc("POST /agent/report", func(w http.ResponseWriter, r *http.Request) {
		secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			http.Error(w, errAuth.Error(), http.StatusUnauthorized)
			return
		}
		var rep report.Report
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&rep); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch err := h.Report(secret, rep); {
		case errors.Is(err, errAuth):
			http.Error(w, err.Error(), http.StatusUnauthorized)
		case errors.Is(err, errOtherMachine), errors.Is(err, errNameTaken):
			http.Error(w, err.Error(), http.StatusForbidden)
		case err != nil:
			http.Error(w, err.Error(), http.StatusConflict)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	// What logins a machine has to have. Answers when that changes.
	mux.HandleFunc("GET /agent/orders", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := waitFor(r.Context(), 45)
		defer cancel()
		secret := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		o, err := h.Orders(ctx, secret, r.URL.Query().Get("node"), r.URL.Query().Get("hash"))
		if errors.Is(err, errAuth) {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		if errors.Is(err, errOtherMachine) || errors.Is(err, errNameTaken) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		reply(w, o, err)
	})
	// For our machines that don't run NixOS: curl .../agent/install.sh | sudo bash
	for name, script := range map[string]string{
		"install.sh":       installScript(h.cfg.PublicURL, h.cfg.Nix),
		"install-macos.sh": installMac(h.cfg.PublicURL),
	} {
		mux.HandleFunc("GET /agent/"+name, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = io.WriteString(w, script)
		})
	}
	// What install.sh installs; there's nothing secret in it
	mux.HandleFunc("GET /agent/download/{program}/{arch}", func(w http.ResponseWriter, r *http.Request) {
		file := r.PathValue("program") + "-" + r.PathValue("arch")
		if !slices.Contains([]string{
			"foxcompute-agent-x86_64", "foxcompute-agent-aarch64", "foxcompute-agent-macos-aarch64",
			"foxcompute-logins-x86_64", "foxcompute-logins-aarch64", "foxcompute-logins-macos-aarch64",
		}, file) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeFile(w, r, filepath.Join(agentDir, file))
	})
	return mux
}

// adminState is everything the page shows.
type adminState struct {
	User     string  `json:"user"`
	URL      string  `json:"url"`
	Overview         // nodes, queue, notes, active servers
	Tokens   []Token `json:"tokens"`
	Machines []Token `json:"machine_tokens"`
	// Gone are machines that aren't listed any more, but were in the last keepUsage
	Gone    []string `json:"gone"`
	History []Rental `json:"history"`
	Orphans []Orphan `json:"orphans"`
	Limits  Limits   `json:"limits"`
	CanRent []string `json:"can_rent"`
}

func (h *Hub) adminState(user string) adminState {
	s := adminState{
		User: user, URL: h.cfg.PublicURL, Overview: h.Overview(), Limits: h.cfg.Limits,
		Gone: []string{}, History: []Rental{}, Orphans: []Orphan{}, CanRent: []string{},
	}
	for _, p := range h.cfg.Market.Providers {
		if p.CanRent() {
			s.CanRent = append(s.CanRent, p.Name())
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	list := func(tokens map[string]*Token) []Token {
		out := []Token{}
		for id, t := range tokens {
			c := *t
			c.ID, c.Hash = id, ""
			out = append(out, c)
		}
		slices.SortFunc(out, func(a, b Token) int { return strings.Compare(a.Name+" "+a.ID, b.Name+" "+b.ID) })
		return out
	}
	s.Tokens, s.Machines = list(h.st.Tokens), list(h.st.MachineTokens)
	for _, r := range slices.Backward(h.st.Rentals) {
		if !r.active() && r.State != RentalPending && len(s.History) < 20 {
			s.History = append(s.History, *r)
		}
	}
	for _, name := range h.usage.nodes() {
		if h.st.Nodes[name] == nil {
			s.Gone = append(s.Gone, name)
		}
	}
	s.Orphans = append(s.Orphans, h.orphans...)
	return s
}

// AdminHandler serves the people. It must only be reachable through the login,
// which sets X-Preferred-Username.
func (h *Hub) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		reply(w, h.adminState(user(r)), nil)
	})
	mux.HandleFunc("GET /api/usage", func(w http.ResponseWriter, r *http.Request) {
		hours, err := strconv.Atoi(r.URL.Query().Get("hours"))
		if err != nil {
			http.Error(w, "hours has to be a number", http.StatusBadRequest)
			return
		}
		u, err := h.Usage(hours)
		reply(w, u, err)
	})
	mux.HandleFunc("GET /api/claims/{id}/usage", func(w http.ResponseWriter, r *http.Request) {
		u, err := h.ClaimUsage(r.PathValue("id"))
		reply(w, u, err)
	})
	type decision struct {
		MaxCost float64 `json:"max_cost"`
		Hours   int     `json:"hours"`
		Reason  string  `json:"reason"`
		Name    string  `json:"name"`
		// Of a machine
		Description string   `json:"description"`
		Reserve     *Reserve `json:"reserve"`
		Priority    float64  `json:"priority"`
		Untrusted   *bool    `json:"untrusted"`
	}
	post := func(path string, f func(r *http.Request, id string, d decision) (any, error)) {
		mux.HandleFunc("POST /api/"+path, func(w http.ResponseWriter, r *http.Request) {
			var d decision
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&d); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			out, err := f(r, r.PathValue("id"), d)
			reply(w, out, err)
		})
	}
	done := map[string]bool{"ok": true}
	post("servers/{id}/approve", func(r *http.Request, id string, d decision) (any, error) {
		return done, h.Approve(r.Context(), id, user(r), d.MaxCost)
	})
	post("servers/{id}/reject", func(r *http.Request, id string, d decision) (any, error) {
		return done, h.Reject(id, user(r), d.Reason)
	})
	post("servers/{id}/extend", func(r *http.Request, id string, d decision) (any, error) {
		return done, h.DecideExtension(id, user(r), d.Hours, true)
	})
	post("servers/{id}/refuse-extension", func(r *http.Request, id string, d decision) (any, error) {
		return done, h.DecideExtension(id, user(r), d.Hours, false)
	})
	post("servers/{id}/end", func(r *http.Request, id string, _ decision) (any, error) {
		_, err := h.EndServer("", id, "ended by "+user(r))
		return done, err
	})
	mux.HandleFunc("POST /api/nodes/{id}/settings", func(w http.ResponseWriter, r *http.Request) {
		var s Settings
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&s); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		err := h.SetNode(r.PathValue("id"), s)
		if err == nil {
			slog.Info("machine set", "machine", r.PathValue("id"), "by", user(r), "enabled", s.Enabled == nil || *s.Enabled, "quiet", s.Quiet)
		}
		reply(w, done, err)
	})
	post("nodes/{id}/description", func(r *http.Request, id string, d decision) (any, error) {
		err := h.SetDescription(id, d.Description)
		if err == nil {
			slog.Info("machine described", "machine", id, "by", user(r))
		}
		return done, err
	})
	post("nodes/{id}/reserve", func(r *http.Request, id string, d decision) (any, error) {
		if d.Reserve == nil {
			return nil, errors.New("no reserve given")
		}
		err := h.SetReserve(id, *d.Reserve)
		if err == nil {
			slog.Info("reserve set", "machine", id, "by", user(r), "threads", d.Reserve.Threads, "memory_gb", d.Reserve.MemoryGB)
		}
		return done, err
	})
	post("nodes/{id}/priority", func(r *http.Request, id string, d decision) (any, error) {
		err := h.SetPriority(id, d.Priority)
		if err == nil {
			slog.Info("priority set", "machine", id, "by", user(r), "priority", d.Priority)
		}
		return done, err
	})
	post("nodes/{id}/untrusted", func(r *http.Request, id string, d decision) (any, error) {
		if d.Untrusted == nil {
			return nil, errors.New("untrusted has to be true or false")
		}
		err := h.SetUntrusted(id, *d.Untrusted)
		if err == nil {
			slog.Info("untrusted claims set", "machine", id, "by", user(r), "allowed", *d.Untrusted)
		}
		return done, err
	})
	post("nodes/{id}/delete", func(r *http.Request, id string, _ decision) (any, error) {
		err := h.DeleteNode(id)
		if err == nil {
			slog.Info("machine deleted", "machine", id, "by", user(r))
		}
		return done, err
	})
	post("claims/{id}/release", func(_ *http.Request, id string, _ decision) (any, error) {
		_, err := h.Release("", id)
		return done, err
	})
	post("notes/{id}/delete", func(_ *http.Request, id string, _ decision) (any, error) {
		return done, h.DeleteNote(id)
	})
	post("tokens", func(r *http.Request, _ string, d decision) (any, error) {
		secret, err := h.CreateToken(d.Name, user(r))
		return map[string]string{"token": secret}, err
	})
	post("tokens/delete", func(_ *http.Request, _ string, d decision) (any, error) {
		return done, h.DeleteToken(d.Name)
	})
	post("machine-tokens", func(r *http.Request, _ string, _ decision) (any, error) {
		secret, err := h.CreateMachineToken(user(r))
		return map[string]string{"token": secret}, err
	})
	post("machine-tokens/{id}/delete", func(_ *http.Request, id string, _ decision) (any, error) {
		return done, h.DeleteMachineToken(id)
	})

	// Refuses what other sites make a logged-in browser send
	guarded := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user(r) == "" {
			http.Error(w, "not logged in", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		w.Header().Set("Cache-Control", "no-cache")
		guarded.ServeHTTP(w, r)
	})
}

func user(r *http.Request) string { return r.Header.Get("X-Preferred-Username") }

func reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// NewServer has timeouts that leave room for the calls that wait.
func NewServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute, IdleTimeout: 2 * time.Minute}
}
