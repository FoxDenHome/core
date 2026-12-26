// Package hub knows the machines, hands out claims on them, and rents more
// after a person has said yes.
package hub

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/market"
	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

// Node is a machine that reports.
type Node struct {
	Report report.Report `json:"report"`
	Seen   time.Time     `json:"seen"`
	// Rental is the ID of the request the machine was rented for, "" for our own.
	Rental string `json:"rental,omitempty"`
}

type ClaimState string

const (
	ClaimQueued   ClaimState = "queued"
	ClaimActive   ClaimState = "active"
	ClaimReleased ClaimState = "released"
	ClaimExpired  ClaimState = "expired"
)

// Want is what a claim asks for. Threads and MemoryGB are its request: they are
// reserved, and never promised twice. The limits are how far it may go beyond that
// with what is idle, so those of all claims can add up to more than there is.
type Want struct {
	Node          string   `json:"node,omitempty" jsonschema:"only this machine; leave out to let the hub pick the best one"`
	Threads       int      `json:"threads" jsonschema:"request: CPU threads you expect to keep busy. They are reserved for you, so nobody else can claim them"`
	MemoryGB      float64  `json:"memory_gb" jsonschema:"request: memory you expect to use in GB, such as 0.5 for 512 MB. It is reserved for you, so nobody else can claim it"`
	LimitThreads  float64  `json:"limit_threads,omitempty" jsonschema:"limit: most CPU threads you may use while the machine has them to spare, at least threads; 1.5 times threads if left out"`
	LimitMemoryGB float64  `json:"limit_memory_gb,omitempty" jsonschema:"limit: most memory in GB you may use while no other claim needs it, at least memory_gb; 1.25 times memory_gb if left out. What is beyond memory_gb isn't reserved: processes are killed when others claim it"`
	DiskGB        float64  `json:"disk_gb,omitempty" jsonschema:"free disk space needed on one filesystem"`
	GPU           bool     `json:"gpu,omitempty" jsonschema:"you want to use a GPU: gives access to all GPUs of the machine, shared with other claims that asked for it. Without it the login can't use any"`
	VRAMGB        float64  `json:"vram_gb,omitempty" jsonschema:"least VRAM of the GPU, with gpu"`
	OS            string   `json:"os,omitempty" jsonschema:"linux or macos; linux if left out"`
	Arch          string   `json:"arch,omitempty" jsonschema:"what the CPU itself is: x86_64 or aarch64"`
	RunsArch      string   `json:"runs_arch,omitempty" jsonschema:"architecture whose programs and containers it has to run, natively or emulated (cpu.emulated_archs), such as aarch64. Emulation is several times slower; use arch if you need the real thing"`
	Level         int      `json:"min_x86_64_level,omitempty" jsonschema:"least x86-64 level: 3 needs AVX2, 4 needs AVX-512"`
	Features      []string `json:"features,omitempty" jsonschema:"CPU features needed, as list_compute spells them, such as avx512f, sha_ni or amx_tile"`
	KVM           bool     `json:"kvm,omitempty" jsonschema:"you need to run VMs"`
	Tools         []string `json:"tools,omitempty" jsonschema:"tools the machine must have, as list_compute names them, such as nix or podman"`
	Untrusted     bool     `json:"untrusted,omitempty" jsonschema:"for code you don't trust: the login has the internet, but neither the LAN nor the machine's localhost and Nix daemon. Not all machines can do it"`
	Exclusive     bool     `json:"exclusive,omitempty" jsonschema:"no other claims on the machine meanwhile, for benchmarks"`
}

type Claim struct {
	ID      string     `json:"id"`
	Token   string     `json:"token" jsonschema:"the access token it was made with"`
	Agent   string     `json:"agent"`
	Purpose string     `json:"purpose"`
	Want    Want       `json:"want"`
	State   ClaimState `json:"state"`
	Node    string     `json:"node,omitempty"`
	Minutes int        `json:"minutes"`
	Created time.Time  `json:"created"`
	Started time.Time  `json:"started,omitzero" jsonschema:"when it got its part of the machine"`
	// Expires is the end of the claim, or of the wait in the queue.
	Expires time.Time `json:"expires"`
	Ended   time.Time `json:"ended,omitzero"`
	Message string    `json:"message,omitempty" jsonschema:"why it ended early"`
	// Slot is the login of the machine it has, from 1; 0 if the machine makes none
	Slot int `json:"slot,omitempty"`
	// Local claims are only announced: the work runs outside of foxcompute, as whoever started it
	Local  bool   `json:"local,omitempty" jsonschema:"only announced with announce_local_work: it has no login and no limits, but what it said it uses is taken into account"`
	SSHKey string `json:"ssh_key,omitempty"`
}

type Note struct {
	ID      string    `json:"id"`
	Token   string    `json:"token"`
	Agent   string    `json:"agent"`
	Text    string    `json:"text"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
}

type RentalState string

const (
	RentalPending  RentalState = "pending"  // waits for a person
	RentalRejected RentalState = "rejected" // by a person
	RentalCanceled RentalState = "canceled" // by the agent, before approval
	RentalCreating RentalState = "creating" // approved
	RentalRunning  RentalState = "running"
	RentalDeleting RentalState = "deleting"
	RentalDeleted  RentalState = "deleted"
	RentalFailed   RentalState = "failed" // nothing was rented
)

// Rental is a request for a server, and then that server.
type Rental struct {
	ID      string       `json:"id"`
	Token   string       `json:"token"`
	Agent   string       `json:"agent"`
	Reason  string       `json:"reason"`
	Name    string       `json:"name"`
	Offer   market.Offer `json:"offer"`
	Hours   int          `json:"hours"`
	MaxCost float64      `json:"max_cost" jsonschema:"price for all hours, in the offer's currency"`
	State   RentalState  `json:"state"`
	Created time.Time    `json:"created"`

	DecidedBy string    `json:"decided_by,omitempty"`
	Decided   time.Time `json:"decided,omitzero"`
	Message   string    `json:"message,omitempty" jsonschema:"why it was rejected, failed or deleted"`

	ServerID string `json:"server_id,omitempty"`
	IPv4     string `json:"ipv4,omitempty"`
	// Expires is when the hub deletes the server.
	Expires time.Time `json:"expires,omitzero"`
	// An extension that waits for a person.
	ExtendHours  int    `json:"extend_hours,omitempty"`
	ExtendReason string `json:"extend_reason,omitempty"`
}

func (r *Rental) active() bool {
	return r.State == RentalCreating || r.State == RentalRunning || r.State == RentalDeleting
}

// Token lets agents use the MCP server, or the machine it is named after report.
// It can't approve anything.
type Token struct {
	ID        string    `json:"id,omitempty"` // only set for the admin page
	Name      string    `json:"name"`
	Hash      string    `json:"hash"`
	CreatedBy string    `json:"created_by"`
	Created   time.Time `json:"created"`
	LastUsed  time.Time `json:"last_used,omitzero"`
}

type state struct {
	Nodes   map[string]*Node  `json:"nodes"`
	Claims  []*Claim          `json:"claims"`
	Notes   []*Note           `json:"notes"`
	Rentals []*Rental         `json:"rentals"`
	Tokens  map[string]*Token `json:"tokens"`
	// What single machines of our own report with, by ID. The name of one is the host
	// name of the first machine that used it, and empty until then
	MachineTokens map[string]*Token `json:"machine_tokens"`
	// Hashes of the tokens rented servers report with, by rental
	NodeTokens map[string]string `json:"node_tokens"`
	// The tokens themselves, only until the provider has what it needs to set the
	// server up: a try that is interrupted has to go on with the same one
	SetupSecrets map[string]string `json:"setup_secrets,omitempty"`
	// By machine
	Settings map[string]*Settings `json:"settings"`
	// Keys are SSHKeys' as of the last time it worked
	Keys []string `json:"keys"`
}

type Limits struct {
	Servers   int     `json:"servers"`       // rented at the same time
	Hourly    float64 `json:"hourly_price"`  // of one server
	Hours     int     `json:"hours"`         // per request
	TotalCost float64 `json:"request_price"` // of one request
}

// Nix is what install.sh puts on machines that don't run NixOS.
type Nix struct {
	Version string `json:"version"` // of Nix, the latest if empty
	Nixpkgs string `json:"nixpkgs"` // revision, nixos-unstable if empty
}

type Config struct {
	StateFile  string
	PublicURL  string
	AgentToken string // of all our own machines that have none for themselves
	Limits     Limits
	Nix        Nix
	Market     *market.Market
	// SSHKeys returns the public keys that can log in to rented servers and claims.
	SSHKeys func() ([]string, error)
	// Notify tells the people who approve.
	Notify func(subject, body string)
	Now    func() time.Time // for tests
}

type Hub struct {
	cfg Config

	mu      sync.Mutex
	st      state
	changed chan struct{} // closed on every change
	orphans []Orphan
	usage   *usage
	// One pass of the rental worker at a time; it guards missing, which counts
	// the looks in a row that didn't find a server
	work    sync.Mutex
	missing map[string]int
}

func New(cfg Config) (*Hub, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	h := &Hub{cfg: cfg, changed: make(chan struct{}), missing: map[string]int{}}
	b, err := os.ReadFile(cfg.StateFile)
	if err == nil {
		err = json.Unmarshal(b, &h.st)
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the state: %w", err)
	}
	if h.usage, err = openUsage(filepath.Join(filepath.Dir(cfg.StateFile), "usage"), cfg.Now()); err != nil {
		return nil, fmt.Errorf("reading the usage: %w", err)
	}
	if h.st.Nodes == nil {
		h.st.Nodes = map[string]*Node{}
	}
	if h.st.Tokens == nil {
		h.st.Tokens = map[string]*Token{}
	}
	if h.st.MachineTokens == nil {
		h.st.MachineTokens = map[string]*Token{}
	}
	if h.st.NodeTokens == nil {
		h.st.NodeTokens = map[string]string{}
	}
	if h.st.SetupSecrets == nil {
		h.st.SetupSecrets = map[string]string{}
	}
	if h.st.Settings == nil {
		h.st.Settings = map[string]*Settings{}
	}
	return h, nil
}

// save writes the state and wakes everyone who waits for a change. h.mu is held.
func (h *Hub) save() error {
	close(h.changed)
	h.changed = make(chan struct{})
	b, err := json.Marshal(h.st)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(h.cfg.StateFile), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) //nolint:errcheck // gone after the rename
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), h.cfg.StateFile)
}

func (h *Hub) saveOrLog() {
	if err := h.save(); err != nil {
		slog.Error("saving the state", "err", err)
	}
}

// Save is for the regular save that keeps what machines reported last.
func (h *Hub) Save() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.saveOrLog()
}

// Close saves what there is when the hub stops.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.usage.finishAll(h.cfg.Now())
	h.saveOrLog()
}

func newID(prefix string) string {
	return prefix + "-" + strings.ToLower(rand.Text()[:8])
}

func newSecret() (secret, hash string) {
	secret = "fxc_" + rand.Text()
	return secret, hashOf(secret)
}

func hashOf(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// CreateToken returns the secret, which isn't kept.
func (h *Hub) CreateToken(name, by string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return "", errors.New("a token needs a name of up to 64 characters")
	}
	if h.st.Tokens[name] != nil {
		return "", errors.New("there already is a token of that name")
	}
	secret, hash := newSecret()
	h.st.Tokens[name] = &Token{Name: name, Hash: hash, CreatedBy: by, Created: h.cfg.Now().UTC()}
	return secret, h.save()
}

func (h *Hub) DeleteToken(name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.st.Tokens[name] == nil {
		return errors.New("no such token")
	}
	delete(h.st.Tokens, name)
	return h.save()
}

var hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,62}[A-Za-z0-9])?$`)

// CreateMachineToken returns the secret, which isn't kept. It lets one machine report:
// the first that uses it.
func (h *Hub) CreateMachineToken(by string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	secret, hash := newSecret()
	h.st.MachineTokens[newID("m")] = &Token{Hash: hash, CreatedBy: by, Created: h.cfg.Now().UTC()}
	return secret, h.save()
}

func (h *Hub) DeleteMachineToken(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.st.MachineTokens[id] == nil {
		return errors.New("no such token")
	}
	delete(h.st.MachineTokens, id)
	return h.save()
}

// hasMachineToken tells whether a machine of that name has a token of its own. h.mu is held.
func (h *Hub) hasMachineToken(name string) bool {
	for _, t := range h.st.MachineTokens {
		if t.Name == name {
			return true
		}
	}
	return false
}

// checkOurs tells whether a token is one of our own machines', and lets the machine
// of that name use it. The token is returned if no machine has it yet. h.mu is held.
func (h *Hub) checkOurs(secret, node string) (ours bool, unused *Token, err error) {
	hash := hashOf(secret)
	if h.cfg.AgentToken != "" && hash == hashOf(h.cfg.AgentToken) {
		return true, nil, nil
	}
	for _, t := range h.st.MachineTokens {
		if t.Hash != hash {
			continue
		}
		if t.Name == "" {
			return true, t, h.canTakeName(node)
		}
		if t.Name != node {
			return true, nil, errOtherMachine
		}
		t.LastUsed = h.cfg.Now().UTC()
		return true, nil, nil
	}
	return false, nil, nil
}

// canTakeName tells whether a new token can become that of a machine of that name. One
// that is offline may have been set up anew. h.mu is held.
func (h *Hub) canTakeName(name string) error {
	if !hostName.MatchString(name) {
		return errors.New("that is not a host name")
	}
	if n := h.st.Nodes[name]; n != nil && (n.Rental != "" || h.online(n)) {
		return errNameTaken
	}
	if slices.ContainsFunc(h.st.Rentals, func(r *Rental) bool {
		return r.Name == name && (r.active() || r.State == RentalPending)
	}) {
		return errNameTaken
	}
	return nil
}

// bind makes a new token that of a machine, in place of any it had. h.mu is held.
func (h *Hub) bind(t *Token, name string) {
	for id, old := range h.st.MachineTokens {
		if old.Name == name {
			delete(h.st.MachineTokens, id)
		}
	}
	t.Name = name
	t.LastUsed = h.cfg.Now().UTC()
	slog.Info("a machine got its token", "machine", name, "by", t.CreatedBy)
}

// CheckToken returns the name of an agents' token.
func (h *Hub) CheckToken(secret string) (string, bool) {
	hash := hashOf(secret)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, t := range h.st.Tokens {
		if t.Hash == hash {
			t.LastUsed = h.cfg.Now().UTC()
			return t.Name, true
		}
	}
	return "", false
}

var (
	errAuth         = errors.New("invalid token")
	errOtherMachine = errors.New("the token is for a machine of another name")
	errNameTaken    = errors.New("another machine of that name is online, or a server is rented under it")
)

// Report takes in a machine's report. Rented servers have a token of their own,
// which only lets them report as themselves. So do our machines that were given one,
// which becomes that of the first machine to report with it.
func (h *Hub) Report(secret string, r report.Report) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.cfg.Now().UTC()
	n := &Node{Report: r, Seen: now}
	ours, unused, err := h.checkOurs(secret, r.Hostname)
	if err != nil {
		return err
	} else if !ours {
		rental := h.rentalOf(secret)
		if rental == nil {
			return errAuth
		}
		n.Rental = rental.ID
		n.Report.Hostname = rental.Name
		n.Report.Meta = report.Meta{
			SSH: rental.IPv4,
			// 0 if setting them up failed
			Logins:    max(0, min(r.Meta.Logins, 99)),
			LoginPort: r.Meta.LoginPort,
		}
	} else if old := h.st.Nodes[r.Hostname]; old != nil && old.Rental != "" {
		return errors.New("a rented server has that name")
	}
	if n.Report.Hostname == "" {
		return errors.New("no hostname")
	}
	if unused != nil {
		h.bind(unused, r.Hostname)
	}
	old := h.st.Nodes[n.Report.Hostname]
	h.st.Nodes[n.Report.Hostname] = n
	h.usage.report(n.Report, now)
	for _, c := range h.loginsOn(n.Report.Hostname) {
		if h.login(c).HostKey != "" { // or the login may still be that of the claim before
			h.usage.reportClaim(c, n.Report, now)
		}
	}
	if h.schedule() || unused != nil || old == nil ||
		!slices.Equal(old.Report.Logins, n.Report.Logins) {
		h.saveOrLog()
	}
	return nil
}

const offlineAfter = time.Minute

func (h *Hub) online(n *Node) bool { return h.cfg.Now().Sub(n.Seen) < offlineAfter }

// rentalOf is the rented server that has a token, nil if none has. h.mu is held.
func (h *Hub) rentalOf(secret string) *Rental {
	hash := hashOf(secret)
	for id, want := range h.st.NodeTokens {
		if want == hash {
			if r := h.rental(id); r != nil && r.active() {
				return r
			}
		}
	}
	return nil
}

func (h *Hub) rental(id string) *Rental {
	i := slices.IndexFunc(h.st.Rentals, func(r *Rental) bool { return r.ID == id })
	if i < 0 {
		return nil
	}
	return h.st.Rentals[i]
}

// PostNote leaves a note for other agents.
func (h *Hub) PostNote(token, agent, text string, hours int) (Note, error) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 2000 {
		return Note{}, errors.New("a note needs between 1 and 2000 characters")
	}
	if hours <= 0 {
		hours = 24
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.st.Notes) >= 200 {
		return Note{}, errors.New("there are 200 notes already")
	}
	now := h.cfg.Now().UTC()
	n := &Note{
		ID: newID("n"), Token: token, Agent: short(agent), Text: text,
		Created: now, Expires: now.Add(time.Duration(min(hours, 14*24)) * time.Hour),
	}
	h.st.Notes = append(h.st.Notes, n)
	return *n, h.save()
}

func (h *Hub) DeleteNote(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.st.Notes = slices.DeleteFunc(h.st.Notes, func(n *Note) bool { return n.ID == id })
	return h.save()
}

func short(s string) string {
	s = strings.TrimSpace(s)
	return strings.ToValidUTF8(s[:min(len(s), 300)], "")
}
