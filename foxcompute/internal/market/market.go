// Package market lists what cloud providers rent out by the hour, and rents it.
package market

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Offer is one kind of server in one location.
type Offer struct {
	ID       string `json:"id" jsonschema:"pass this to request_server"`
	Provider string `json:"provider"`
	Plan     string `json:"plan"`
	Kind     string `json:"kind" jsonschema:"vm or bare-metal"`
	Location string `json:"location"`
	Arch     string `json:"arch"`
	// Emulated is what the hub sets up on it
	Emulated []string `json:"emulated_archs,omitempty" jsonschema:"architectures whose programs and containers it will run by emulation, several times slower"`
	Threads  int      `json:"threads" jsonschema:"0 if unknown"`
	// Dedicated threads aren't shared with other customers.
	Dedicated    bool    `json:"dedicated"`
	CPU          string  `json:"cpu,omitempty" jsonschema:"what the provider says about the CPU; VMs don't tell the exact model before they run"`
	MemoryGB     float64 `json:"memory_gb"`
	DiskGB       int     `json:"disk_gb"`
	GPU          string  `json:"gpu,omitempty"`
	PriceHourly  float64 `json:"price_hourly"`
	PriceMonthly float64 `json:"price_monthly_cap,omitempty" jsonschema:"what a full month costs at most"`
	Currency     string  `json:"currency"`
	// Available is the provider's hint, not a promise.
	Available bool `json:"available"`
}

// Server is a rented server that carries our label.
type Server struct {
	ID        string
	RequestID string
	Kind      string
	Status    string
	IPv4      string // empty until it can be reached
	// Ordered servers aren't handed over yet, and cost nothing until they are.
	Ordered bool
	// HostKeys are the fingerprints (SHA256 or MD5) of what it has for Install to log in to, by type.
	HostKeys map[string]string
}

type Spec struct {
	RequestID string
	Name      string
	Offer     Offer
	UserData  string
	// Secret is the same in Create and Install of one server, and known to nobody else.
	Secret string
	// SSHKeys may log in as root.
	SSHKeys []string
}

type Provider interface {
	Name() string
	// CanRent is false without credentials.
	CanRent() bool
	Offers(ctx context.Context) ([]Offer, error)
	Create(ctx context.Context, spec Spec) (Server, error)
	// Servers lists the servers the hub made, by the label Create gives them.
	Servers(ctx context.Context) ([]Server, error)
	// Delete succeeds if the server is already gone.
	Delete(ctx context.Context, s Server) error
}

// Installer is a provider whose servers come without a system: Create doesn't run
// the user data, Install does, once the server has an address.
type Installer interface {
	// Install starts putting a system on the server that runs the user data. It is
	// called until it succeeds, and does nothing if that is going on already.
	Install(ctx context.Context, s Server, spec Spec) error
}

// What the servers the hub made are labeled with
const (
	labelValue   = "foxcompute"
	labelRequest = "foxcompute-request"
)

// Refused is a provider's definite no: nothing was made. After any other error
// of Create there may be a server.
type Refused struct {
	Status  int
	Message string
}

func (e *Refused) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message) }

type api struct {
	base, token string
	client      *http.Client
}

func newAPI(base, token string) api {
	return api{base: base, token: token, client: &http.Client{Timeout: 30 * time.Second}}
}

func (a api) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return err
	}
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return send(a.client, req, out)
}

func send(client *http.Client, req *http.Request, out any) error {
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		msg := strings.TrimSpace(string(b))
		msg = msg[:min(len(msg), 500)]
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout {
			return fmt.Errorf("%s %s: %s: %s", req.Method, req.URL.Path, resp.Status, msg)
		}
		return &Refused{resp.StatusCode, msg}
	}
	if out == nil || len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}

func ignoreGone(err error) error {
	var r *Refused
	if errors.As(err, &r) && r.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// Market is all providers together, with their offers cached.
type Market struct {
	Providers []Provider

	mu     sync.Mutex
	cached map[string]cached
}

type cached struct {
	at     time.Time
	offers []Offer
}

const cacheFor = 10 * time.Minute

func (m *Market) Provider(name string) Provider {
	for _, p := range m.Providers {
		if p.Name() == name {
			return p
		}
	}
	return nil
}

// Offers returns what all providers have, and why some of them have nothing.
func (m *Market) Offers(ctx context.Context) (offers []Offer, problems []string) {
	for _, p := range m.Providers {
		o, err := m.offers(ctx, p, cacheFor)
		if err != nil {
			problems = append(problems, p.Name()+": "+err.Error())
		}
		offers = append(offers, o...)
	}
	return offers, problems
}

// emulated is what qemu-user-static, which userdata.sh installs, adds to an architecture.
func emulated(arch string) []string {
	all := []string{"aarch64", "ppc64le", "riscv64", "s390x", "x86_64"}
	return slices.DeleteFunc(all, func(a string) bool { return a == arch })
}

func (m *Market) offers(ctx context.Context, p Provider, maxAge time.Duration) ([]Offer, error) {
	m.mu.Lock()
	c, ok := m.cached[p.Name()]
	m.mu.Unlock()
	if ok && time.Since(c.at) < maxAge {
		return c.offers, nil
	}
	o, err := p.Offers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range o {
		o[i].Emulated = emulated(o[i].Arch)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cached == nil {
		m.cached = map[string]cached{}
	}
	m.cached[p.Name()] = cached{time.Now(), o}
	return o, nil
}

// Offer looks one up, no older than maxAge.
func (m *Market) Offer(ctx context.Context, id string, maxAge time.Duration) (Offer, error) {
	name, _, _ := strings.Cut(id, "/")
	p := m.Provider(name)
	if p == nil {
		return Offer{}, fmt.Errorf("no provider %q", name)
	}
	offers, err := m.offers(ctx, p, maxAge)
	if err != nil {
		return Offer{}, err
	}
	i := slices.IndexFunc(offers, func(o Offer) bool { return o.ID == id })
	if i < 0 {
		return Offer{}, fmt.Errorf("no offer %q (any more)", id)
	}
	return offers[i], nil
}

func offerID(provider, plan, location string) string {
	return provider + "/" + plan + "/" + location
}
