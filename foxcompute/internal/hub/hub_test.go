package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/FoxDenHome/core/foxcompute/internal/market"
	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

const agentToken = "machines"

// cloud is a provider whose servers are only in memory.
type cloud struct {
	offer     market.Offer
	servers   []market.Server
	created   int
	userData  string
	createErr error
	loseReply bool // makes the server, but answers with createErr
	hide      bool // lists nothing
}

func (c *cloud) Name() string  { return "cloud" }
func (c *cloud) CanRent() bool { return true }
func (c *cloud) Offers(context.Context) ([]market.Offer, error) {
	return []market.Offer{c.offer}, nil
}
func (c *cloud) Create(_ context.Context, s market.Spec) (market.Server, error) {
	if c.createErr != nil && !c.loseReply {
		return market.Server{}, c.createErr
	}
	c.created++
	c.userData = s.UserData
	srv := market.Server{ID: "1", RequestID: s.RequestID, Kind: "vm", IPv4: "192.0.2.1"}
	c.servers = append(c.servers, srv)
	return srv, c.createErr
}
func (c *cloud) Servers(context.Context) ([]market.Server, error) {
	if c.hide {
		return nil, nil
	}
	return c.servers, nil
}
func (c *cloud) Delete(context.Context, market.Server) error {
	c.servers = nil
	return nil
}

type env struct {
	*Hub
	t     *testing.T
	now   time.Time
	cloud *cloud
}

func newEnv(t *testing.T) *env {
	e := &env{t: t, now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	e.cloud = &cloud{offer: market.Offer{ID: "cloud/big/here", Provider: "cloud", Plan: "big", Threads: 16, MemoryGB: 32, PriceHourly: 0.5, Currency: "EUR", Available: true}}
	e.open(filepath.Join(t.TempDir(), "state.json"))
	return e
}

func (e *env) open(file string) {
	h, err := New(Config{
		StateFile: file, PublicURL: "https://hub.example", AgentToken: agentToken,
		Limits:  Limits{Servers: 1, Hourly: 1, Hours: 48, TotalCost: 20},
		Market:  &market.Market{Providers: []market.Provider{e.cloud}},
		SSHKeys: func() ([]string, error) { return []string{"ssh-ed25519 AAAA it's me"}, nil },
		Now:     func() time.Time { return e.now },
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.Hub = h
}

func (e *env) machine(name string, threads int, memory float64, change func(*report.Report)) {
	e.t.Helper()
	r := report.Report{Hostname: name, Meta: report.Meta{SSH: name + ".example", Logins: 16, LoginPort: 2300}}
	r.CPU = report.CPU{Arch: "x86_64", Level: 3, Threads: threads, Year: 2020}
	r.Memory = report.Memory{TotalGB: memory, AvailableGB: memory}
	if change != nil {
		change(&r)
	}
	if err := e.Report(agentToken, r); err != nil {
		e.t.Fatal(err)
	}
	if e.settings(name).Reserve == nil {
		e.keep(name, 0, 0)
	}
}

// keep sets what a machine keeps for itself; nothing, for those of machine.
func (e *env) keep(name string, threads int, memory float64) {
	e.t.Helper()
	if err := e.SetReserve(name, Reserve{threads, memory}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) claimOK(w Want) Claim {
	e.t.Helper()
	c, err := e.Claim("t", "agent", "test", w, 60, true, "")
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func (e *env) request(hours int) Rental {
	e.t.Helper()
	r, err := e.RequestServer(context.Background(), "t", "agent", "test", "builder", "cloud/big/here", hours)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) state(id string) RentalState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.rental(id).State
}

func TestClaimsShareAndQueue(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 16, 64, nil)
	e.keep("a", 4, 0)
	first := e.claimOK(Want{Threads: 8, MemoryGB: 8})
	if first.State != ClaimActive || first.Node != "a" {
		t.Fatalf("%+v", first)
	}
	second := e.claimOK(Want{Threads: 8, MemoryGB: 8}) // 4 of 12 left
	if second.State != ClaimQueued {
		t.Fatalf("%+v", second)
	}
	if small := e.claimOK(Want{Threads: 4, MemoryGB: 8}); small.State != ClaimActive {
		t.Fatalf("a claim that fits waits behind one that doesn't: %+v", small)
	}
	if _, err := e.Claim("t", "agent", "test", Want{Threads: 13, MemoryGB: 1}, 0, true, ""); err == nil {
		t.Error("queued a claim that can never fit")
	}
	if _, err := e.Release("other", first.ID); err == nil {
		t.Error("released someone else's claim")
	}
	got := make(chan Claim)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c, _ := e.WaitClaim(ctx, "t", second.ID)
		got <- c
	}()
	if _, err := e.Release("t", first.ID); err != nil {
		t.Fatal(err)
	}
	if c := <-got; c.State != ClaimActive {
		t.Errorf("room was freed, but: %+v", c)
	}
}

func TestClaimsExpire(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 8, 8, nil)
	c := e.claimOK(Want{Threads: 8, MemoryGB: 4})
	e.now = e.now.Add(59 * time.Minute)
	e.machine("a", 8, 8, nil) // still online
	if _, err := e.Renew("t", c.ID, 0); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(59 * time.Minute)
	if n := len(e.Overview().Nodes[0].Claims); n != 1 {
		t.Errorf("%d claims after renewing", n)
	}
	e.now = e.now.Add(time.Minute)
	if n := len(e.Overview().Nodes[0].Claims); n != 0 {
		t.Errorf("%d claims after the end", n)
	}
	if _, err := e.Renew("t", c.ID, 0); err == nil {
		t.Error("renewed an expired claim")
	}
}

func TestPick(t *testing.T) {
	e := newEnv(t)
	e.machine("busy", 32, 64, func(r *report.Report) { r.Load.CPUPercent = 95 })
	e.machine("idle", 16, 64, nil)
	e.machine("full", 64, 512, func(r *report.Report) { r.Memory.AvailableGB = 2 })
	e.machine("private", 128, 512, nil)
	e.set("private", false, Quiet{})
	e.machine("laptop", 128, 512, func(r *report.Report) { r.System.OnBattery = true })
	e.machine("gpu", 4, 16, func(r *report.Report) { r.GPUs = []report.GPU{{Name: "x", VRAMGB: 24}} })
	if c := e.claimOK(Want{Threads: 4, MemoryGB: 8}); c.Node != "idle" {
		t.Errorf("picked %s", c.Node)
	}
	if c := e.claimOK(Want{Threads: 1, MemoryGB: 1, GPU: true, VRAMGB: 20}); c.Node != "gpu" {
		t.Errorf("picked %s for the GPU", c.Node)
	}
	if c := e.claimOK(Want{Threads: 1, MemoryGB: 1, GPU: true}); c.Node != "gpu" {
		t.Errorf("claims don't share the GPU: %+v", c)
	}
	e.now = e.now.Add(2 * time.Minute) // nobody reports any more
	if c := e.claimOK(Want{Threads: 1, MemoryGB: 1}); c.State != ClaimQueued {
		t.Errorf("claim on an offline machine: %+v", c)
	}
}

// Work for Linux never lands on a Mac, and the other way round.
func TestPickOS(t *testing.T) {
	e := newEnv(t)
	e.machine("mac", 64, 128, func(r *report.Report) { r.System.Platform = report.MacOS })
	if _, err := e.Claim("t", "agent", "test", Want{Threads: 1, MemoryGB: 1}, 60, true, ""); err == nil || !strings.Contains(err.Error(), "mac runs macos") {
		t.Errorf("only a Mac is there: %v", err)
	}
	e.machine("old", 8, 16, nil) // an agent that doesn't say
	e.machine("new", 4, 8, func(r *report.Report) { r.System.Platform = report.Linux })
	for _, c := range []struct {
		want Want
		node string
	}{
		{Want{Threads: 1, MemoryGB: 1}, "old"},
		{Want{Threads: 1, MemoryGB: 1, OS: "linux", Node: "new"}, "new"},
		{Want{Threads: 1, MemoryGB: 1, OS: "macos"}, "mac"},
	} {
		if got := e.claimOK(c.want); got.Node != c.node {
			t.Errorf("%+v is on %q", c.want, got.Node)
		}
	}
	for _, w := range []Want{{Threads: 1, MemoryGB: 1, OS: "windows"}, {Threads: 1, MemoryGB: 1, OS: "macos", Node: "old"}} {
		if _, err := e.Claim("t", "agent", "test", w, 60, true, ""); err == nil {
			t.Errorf("took %+v", w)
		}
	}
}

// Machines that needn't emulate it come first.
func TestPickRunsArch(t *testing.T) {
	e := newEnv(t)
	e.machine("plain", 64, 128, nil)
	w := Want{Threads: 1, MemoryGB: 1, RunsArch: "aarch64"}
	if _, err := e.Claim("t", "agent", "test", w, 60, true, ""); err == nil || !strings.Contains(err.Error(), "plain can't run aarch64") {
		t.Errorf("%v", err)
	}
	e.machine("emulates", 32, 64, func(r *report.Report) { r.CPU.Emulated = []string{"aarch64"} })
	if c := e.claimOK(w); c.Node != "emulates" {
		t.Errorf("%+v", c)
	}
	e.machine("arm", 8, 16, func(r *report.Report) { r.CPU.Arch = "aarch64" })
	if c := e.claimOK(w); c.Node != "arm" {
		t.Errorf("%+v", c)
	}
	e.cloud.offer.Arch = "x86_64"
	for arch, matches := range map[string]int{"": 1, "x86_64": 1, "aarch64": 1, "sparc": 0} {
		if out := e.search(context.Background(), searchIn{RunsArch: arch}); out.Matches != matches {
			t.Errorf("%q: %+v", arch, out)
		}
	}
	if out := e.search(context.Background(), searchIn{Arch: "aarch64", RunsArch: "aarch64"}); out.Matches != 0 {
		t.Errorf("%+v", out)
	}
}

func TestDownload(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	for _, file := range []string{"foxcompute-agent-macos-aarch64", "foxcompute-logins-macos-aarch64", "foxcompute-logins-x86_64", "secret-x86_64"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]int{
		"foxcompute-agent/macos-aarch64": http.StatusOK, "foxcompute-logins/x86_64": http.StatusOK,
		"foxcompute-logins/macos-aarch64": http.StatusOK, "foxcompute-logins/macos-x86_64": http.StatusNotFound, "secret/x86_64": http.StatusNotFound,
	} {
		w := httptest.NewRecorder()
		e.MachineHandler(dir).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/agent/download/"+path, nil))
		if w.Code != want {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

// A laptop that isn't plugged in is listed, but says why it takes no claims.
func TestOnBattery(t *testing.T) {
	e := newEnv(t)
	e.machine("laptop", 16, 64, nil)
	c := e.claimOK(Want{Threads: 4, MemoryGB: 8})
	look := func() NodeView {
		t.Helper()
		nodes := e.Overview().Nodes
		if len(nodes) != 1 {
			t.Fatalf("%d machines", len(nodes))
		}
		return nodes[0]
	}
	if n := look(); n.Warning != "" || n.Free.Threads != 12 {
		t.Errorf("plugged in: %q, %+v", n.Warning, n.Free)
	}
	e.machine("laptop", 16, 64, func(r *report.Report) { r.System.OnBattery = true })
	if n := look(); n.Warning == "" || n.Closed != "" || n.Free != (Room{}) || len(n.Claims) != 1 {
		t.Errorf("on battery: %+v", n)
	}
	if _, err := e.Renew("t", c.ID, 300); err == nil || !strings.Contains(err.Error(), "on battery") || !e.claimNow(c.ID).Expires.Equal(c.Expires) {
		t.Errorf("renewed on battery: %v", err)
	}
	if now := e.claimNow(c.ID); now.State != ClaimActive {
		t.Errorf("doesn't go on: %+v", now)
	}
	waits := e.claimOK(Want{Threads: 1, MemoryGB: 1})
	if waits.State != ClaimQueued {
		t.Errorf("claimed on battery: %+v", waits)
	}
	e.machine("laptop", 16, 64, nil)
	if n := look(); n.Warning != "" || len(n.Claims) != 2 {
		t.Errorf("plugged in again: %+v", n)
	}
	if _, err := e.Renew("t", c.ID, 60); err != nil {
		t.Errorf("can't be renewed: %v", err)
	}
	e.now = e.now.Add(2 * time.Minute)
	e.machine("other", 16, 64, nil)
	if n := e.Overview().Nodes[0]; n.Online || n.Warning != "" {
		t.Errorf("a warning from before it went offline: %+v", n)
	}
	if _, err := e.Renew("t", c.ID, 60); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Errorf("renewed offline: %v", err)
	}
}

// One that is plugged in with a low battery charges first.
func TestLowBattery(t *testing.T) {
	e := newEnv(t)
	charge := func(percent int) NodeView {
		e.machine("laptop", 16, 64, func(r *report.Report) { r.System.BatteryPercent = &percent })
		return e.Overview().Nodes[0]
	}
	if n := charge(29); n.Warning != "battery at 29%, below 30%, so it takes no new claims" || n.Free != (Room{}) {
		t.Errorf("low: %q, %+v", n.Warning, n.Free)
	}
	if c := e.claimOK(Want{Threads: 1, MemoryGB: 1}); c.State != ClaimQueued {
		t.Errorf("claimed with a low battery: %+v", c)
	}
	if n := charge(30); n.Warning != "" || len(n.Claims) != 1 {
		t.Errorf("charged: %+v", n)
	}
}

func TestExclusive(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 16, 64, nil)
	c := e.claimOK(Want{Threads: 1, MemoryGB: 1, Exclusive: true})
	if o := e.claimOK(Want{Threads: 1, MemoryGB: 1}); o.State != ClaimQueued {
		t.Errorf("shares an exclusive machine: %+v", o)
	}
	if _, err := e.Release("t", c.ID); err != nil {
		t.Fatal(err)
	}
	if o := e.claimOK(Want{Threads: 1, MemoryGB: 1, Exclusive: true}); o.State != ClaimQueued {
		t.Errorf("exclusive on a machine in use: %+v", o)
	}
}

func TestServerLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.request(10)
	if r.MaxCost != 5 {
		t.Errorf("costs %v", r.MaxCost)
	}
	e.Work(ctx)
	if e.cloud.created != 0 {
		t.Fatal("rented without approval")
	}
	if err := e.Approve(ctx, r.ID, "me", 5); err != nil {
		t.Fatal(err)
	}
	if err := e.Approve(ctx, r.ID, "me", 5); err == nil {
		t.Error("approved twice")
	}
	e.Work(ctx)
	e.Work(ctx)
	if e.cloud.created != 1 || e.state(r.ID) != RentalRunning {
		t.Fatalf("%d servers, %s", e.cloud.created, e.state(r.ID))
	}

	// The server reports with the token from its user data, only as itself
	_, rest, _ := strings.Cut(e.cloud.userData, "fxc_")
	secret := "fxc_" + rest[:26]
	rep := report.Report{Hostname: "bengalfox", Meta: report.Meta{SSH: "elsewhere", Logins: 16, LoginPort: 2300}}
	rep.CPU.Threads, rep.Memory.TotalGB, rep.Memory.AvailableGB = 16, 32, 31
	if err := e.Report(secret, rep); err != nil {
		t.Fatal(err)
	}
	if o := e.Overview(); len(o.Nodes) != 1 || o.Nodes[0].Name != "builder" || o.Nodes[0].SSH != "192.0.2.1" {
		t.Errorf("%+v", o.Nodes)
	}
	if _, ok := e.CheckToken(secret); ok {
		t.Error("a machine's token works for MCP")
	}
	c := e.claimOK(Want{Threads: 16, MemoryGB: 8})
	if c.Node != "builder" || c.Slot != 1 {
		t.Errorf("%+v", c)
	}
	// and only gets its own orders
	e.machine("ours", 1, 1, nil)
	if o, err := e.Orders(ctx, secret, "ours", ""); err != nil || len(o.Claims) != 1 || o.Claims[0].Claim != c.ID {
		t.Errorf("%+v %v", o, err)
	}
	if _, err := e.Orders(ctx, agentToken, "builder", ""); err == nil {
		t.Error("our machines' token gets a rented server's orders")
	}
	rep.Meta.Logins = 0
	if err := e.Report(secret, rep); err != nil {
		t.Fatal(err)
	}
	if o := e.serverOut(e.Overview().Servers[0]); !strings.Contains(o.Next, "failed") {
		t.Errorf("%+v", o)
	}
	rep.Meta.Logins = 16

	if _, err := e.RequestExtension("t", r.ID, 5, "more"); err != nil {
		t.Fatal(err)
	}
	if err := e.DecideExtension(r.ID, "me", 4, true); err == nil {
		t.Error("extended by something else than what was seen")
	}
	if err := e.DecideExtension(r.ID, "me", 5, true); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(14 * time.Hour)
	e.Work(ctx)
	if len(e.cloud.servers) != 1 {
		t.Fatal("deleted before the extension was over")
	}
	e.now = e.now.Add(time.Hour)
	for range missingLooks + 1 {
		e.Work(ctx)
	}
	if len(e.cloud.servers) != 0 || e.state(r.ID) != RentalDeleted || len(e.Overview().Nodes) != 1 {
		t.Errorf("not deleted at the end: %s", e.state(r.ID))
	}
	if err := e.Report(secret, rep); err == nil {
		t.Error("a deleted server still reports")
	}
	if _, err := e.Orders(ctx, secret, "builder", ""); !errors.Is(err, errAuth) {
		t.Errorf("a deleted server still gets orders: %v", err)
	}
}

// A lost answer, a restart and a list that lags behind must not rent twice.
func TestNeverRentsTwice(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.request(10)
	if err := e.Approve(ctx, r.ID, "me", 5); err != nil {
		t.Fatal(err)
	}
	e.cloud.createErr, e.cloud.loseReply = errors.New("timeout"), true
	e.Work(ctx)
	e.open(e.cfg.StateFile)
	e.cloud.hide = true
	e.Work(ctx)
	e.Work(ctx)
	e.cloud.hide = false
	e.Work(ctx)
	if e.cloud.created != 1 || e.state(r.ID) != RentalRunning {
		t.Errorf("%d servers, %s", e.cloud.created, e.state(r.ID))
	}
	// Nor may one look that misses it make us forget it
	e.cloud.hide = true
	e.Work(ctx)
	e.cloud.hide = false
	e.Work(ctx)
	if e.state(r.ID) != RentalRunning {
		t.Error("forgot a running server")
	}
}

func TestRefusedAndOrphans(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.request(10)
	if err := e.Approve(ctx, r.ID, "me", 5); err != nil {
		t.Fatal(err)
	}
	e.cloud.createErr = &market.Refused{Status: 412, Message: "sold out"}
	e.cloud.servers = []market.Server{{ID: "9", RequestID: "r-lost"}}
	e.Work(ctx)
	if e.state(r.ID) != RentalFailed {
		t.Error(e.state(r.ID))
	}
	if s := e.adminState("me"); len(s.Orphans) != 1 || len(e.cloud.servers) != 1 {
		t.Errorf("%+v", s.Orphans)
	}
}

// metal is a provider that hands servers over later, without a system.
type metal struct {
	*cloud
	specs      []market.Spec
	installErr error
}

func (m *metal) Create(ctx context.Context, s market.Spec) (market.Server, error) {
	srv, err := m.cloud.Create(ctx, s)
	srv.IPv4, srv.Ordered = "", true
	m.servers = []market.Server{srv}
	m.specs = append(m.specs, s)
	return srv, err
}

func (m *metal) Install(_ context.Context, _ market.Server, s market.Spec) error {
	m.specs = append(m.specs, s)
	return m.installErr
}

func TestDedicatedServer(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := &metal{cloud: e.cloud, installErr: errors.New("still booting")}
	e.cfg.Market.Providers = []market.Provider{m}
	r := e.request(10)
	if err := e.Approve(ctx, r.ID, "me", 5); err != nil {
		t.Fatal(err)
	}
	// The time only starts when it is handed over
	for range 4 {
		e.Work(ctx)
		e.now = e.now.Add(9 * time.Hour)
	}
	if e.cloud.created != 1 || e.state(r.ID) != RentalCreating || len(m.specs) != 1 {
		t.Fatalf("%d servers, %s", e.cloud.created, e.state(r.ID))
	}
	m.servers[0].IPv4, m.servers[0].Ordered = "192.0.2.1", false
	e.Work(ctx)
	if e.state(r.ID) != RentalCreating || !strings.Contains(e.rental(r.ID).Message, "still booting") {
		t.Errorf("%+v", e.rental(r.ID))
	}
	// Goes on with the same token after a restart
	e.open(e.cfg.StateFile)
	e.cfg.Market.Providers = []market.Provider{m}
	m.installErr = nil
	e.Work(ctx)
	if got := e.rental(r.ID); got.State != RentalRunning || got.Message != "" || got.IPv4 != "192.0.2.1" {
		t.Errorf("%+v", got)
	}
	if len(m.specs) != 3 || m.specs[0].Secret == "" || m.specs[2].Secret != m.specs[0].Secret || !strings.Contains(m.specs[2].UserData, m.specs[0].Secret) {
		t.Errorf("%+v", m.specs)
	}
	if len(e.st.SetupSecrets) != 0 {
		t.Error("keeps the token")
	}
	e.Work(ctx)
	if len(m.specs) != 3 {
		t.Error("installed again")
	}
}

func TestApprovalLimits(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.RequestServer(ctx, "t", "a", "r", "builder", "cloud/big/here", 41); err == nil {
		t.Error("over the limit for a request")
	}
	r := e.request(10)
	e.cloud.offer.PriceHourly = 0.8
	if err := e.Approve(ctx, r.ID, "me", r.MaxCost); err == nil {
		t.Error("rented for more than the person saw")
	}
	if err := e.Approve(ctx, r.ID, "me", 8); err != nil {
		t.Fatal(err)
	}
	other, err := e.RequestServer(ctx, "t", "a", "r", "other", "cloud/big/here", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Approve(ctx, other.ID, "me", 1); err == nil {
		t.Error("more servers than the limit")
	}
}

func TestUserDataQuoting(t *testing.T) {
	s := userData("https://hub", "tok", []string{"key it's mine", "second"})
	if !strings.Contains(s, `printf '%s\n' 'key it'\''s mine
second' >>`) || strings.Contains(s, "@KEYS@") {
		t.Error(s)
	}
}

func TestInstallScript(t *testing.T) {
	e := newEnv(t)
	w := httptest.NewRecorder()
	e.MachineHandler(t.TempDir()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/agent/install.sh", nil))
	s := w.Body.String()
	if w.Code != http.StatusOK || !strings.HasPrefix(s, "#!/bin/bash\n") || !strings.Contains(s, "hub='https://hub.example'\n") {
		t.Error(w.Code, s)
	}
	w = httptest.NewRecorder()
	e.MachineHandler(t.TempDir()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/agent/install-macos.sh", nil))
	mac := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(mac, "hub='https://hub.example'\n") {
		t.Error(w.Code, mac)
	}
	for name, script := range map[string]string{"install.sh": s, "install-macos.sh": mac, "userdata.sh": userData("https://hub", "tok", []string{"key"})} {
		if m := regexp.MustCompile("@[A-Z_]+@").FindString(script); m != "" {
			t.Error(name, "still has", m)
		}
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v: %s", name, err, out)
		}
	}
}

// A machine's own token is good for the first machine that uses it, and for nothing else.
func TestMachineToken(t *testing.T) {
	e := newEnv(t)
	secret, err := e.CreateMachineToken("me")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e.CheckToken(secret); ok {
		t.Error("agents can use it")
	}
	e.request(1)
	e.machine("other", 4, 8, nil)
	srv := httptest.NewServer(e.MachineHandler(t.TempDir()))
	defer srv.Close()
	do := func(method, path, body string) int {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	check := func(what string, got, want int) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %d, not %d", what, got, want)
		}
	}
	// What install.sh goes by
	check("orders of one that is online", do("GET", "/agent/orders?node=other", ""), http.StatusForbidden)
	check("report as one that is online", do("POST", "/agent/report", `{"hostname":"other"}`), http.StatusForbidden)
	check("report as a server that was asked for", do("POST", "/agent/report", `{"hostname":"builder"}`), http.StatusForbidden)
	check("report without a name", do("POST", "/agent/report", `{}`), http.StatusConflict)
	check("orders before it reported", do("GET", "/agent/orders?node=box", ""), http.StatusConflict)
	check("report", do("POST", "/agent/report", `{"hostname":"box"}`), http.StatusNoContent)
	check("orders of another", do("GET", "/agent/orders?node=new", ""), http.StatusForbidden)
	check("report as another", do("POST", "/agent/report", `{"hostname":"new"}`), http.StatusForbidden)
	if _, err := e.RequestServer(context.Background(), "t", "agent", "test", "box", "cloud/big/here", 1); err == nil {
		t.Error("a server can get the name")
	}
	check("orders", do("GET", "/agent/orders?node=box", ""), http.StatusOK)

	e.open(e.cfg.StateFile)
	if err := e.Report(secret, report.Report{Hostname: "box"}); err != nil {
		t.Error("after a restart:", err)
	}
	// Set up anew, it gets another
	first := secret
	if secret, err = e.CreateMachineToken("me"); err != nil {
		t.Fatal(err)
	}
	box := report.Report{Hostname: "box"}
	if err := e.Report(secret, box); !errors.Is(err, errNameTaken) {
		t.Error("took the name of a machine that is online:", err)
	}
	e.now = e.now.Add(2 * time.Minute)
	if err := e.Report(secret, box); err != nil {
		t.Error("set up anew:", err)
	}
	if err := e.Report(first, box); !errors.Is(err, errAuth) {
		t.Error("the token from before still works:", err)
	}
	all := e.adminState("me").Machines
	if len(all) != 1 || all[0].Name != "box" || all[0].Hash != "" {
		t.Fatalf("%+v", all)
	}
	if err := e.DeleteMachineToken(all[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := e.Report(secret, box); !errors.Is(err, errAuth) {
		t.Error("after it was revoked:", err)
	}
	if _, err := e.Orders(context.Background(), secret, "box", ""); !errors.Is(err, errAuth) {
		t.Error("orders after it was revoked:", err)
	}
}

func TestDeleteMachine(t *testing.T) {
	e := newEnv(t)
	secret, err := e.CreateMachineToken("me")
	if err != nil {
		t.Fatal(err)
	}
	box := report.Report{Hostname: "box", Meta: report.Meta{SSH: "192.0.2.7", Logins: 2, LoginPort: 2300}}
	box.CPU.Threads, box.Memory = 4, report.Memory{TotalGB: 8, AvailableGB: 8}
	if err := e.Report(secret, box); err != nil {
		t.Fatal(err)
	}
	c := e.claimOK(Want{Threads: 1, MemoryGB: 1})
	e.machine("shared", 4, 8, nil)
	if err := e.DeleteNode("gone"); err == nil {
		t.Error("deleted one that isn't there")
	}
	if err := e.DeleteNode("shared"); err == nil {
		t.Error("deleted one that would come back")
	}
	if err := e.DeleteNode("box"); err != nil {
		t.Fatal(err)
	}
	if o := e.Overview(); len(o.Nodes) != 1 || o.Nodes[0].Name != "shared" {
		t.Errorf("%+v", o.Nodes)
	}
	if c, err := e.WaitClaim(context.Background(), "t", c.ID); err != nil || c.State != ClaimExpired {
		t.Errorf("%+v, %v", c, err)
	}
	if err := e.Report(secret, box); !errors.Is(err, errAuth) {
		t.Error("it can come back:", err)
	}
	e.now = e.now.Add(2 * time.Minute)
	if err := e.DeleteNode("shared"); err != nil {
		t.Error("offline:", err)
	}
}

func TestInstallDefaultAddress(t *testing.T) {
	e := newEnv(t)
	w := httptest.NewRecorder()
	e.MachineHandler(t.TempDir()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/agent/install.sh", nil))
	functions, ok := strings.CutSuffix(w.Body.String(), "\nmain \"$@\"\n")
	if !ok {
		t.Fatal("main isn't called at the end")
	}
	const route = "echo '1.1.1.1 via 192.0.2.1 dev eth0 src 192.0.2.7 uid 0'"
	for _, c := range []struct{ hostname, ip, want string }{
		{"echo box.example", route, "box.example"},
		{"echo box", route, "192.0.2.7"},
		{"echo box.localdomain", route, "192.0.2.7"},
		{"false", route, "192.0.2.7"},
		{"echo box", "false", "box"},
	} {
		script := functions + "\nhostname() { " + c.hostname + "; }\nip() { " + c.ip + "; }\ndefault_address\n"
		out, err := exec.Command("bash", "-c", script).CombinedOutput()
		if err != nil || string(out) != c.want+"\n" {
			t.Errorf("%+v: %v: %s", c, err, out)
		}
	}
}

func TestInstallAgain(t *testing.T) {
	const unit = "ExecStart=/usr/local/bin/foxcompute-agent -hub https://hub.example -token-file x\n"
	const meta = "{\n  \"description\": \"Mine, \\\"ssh\\\": no\",\n  \"ssh\": \"box.example\",\n  \"tags\": [],\n  \"claimable\": false,\n" +
		"  \"logins\": 0,\n  \"login_port\" : 1,\n  \"reserve_threads\": 7\n}\n"
	e := newEnv(t)
	w := httptest.NewRecorder()
	e.MachineHandler(t.TempDir()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/agent/install.sh", nil))
	functions, ok := strings.CutSuffix(w.Body.String(), "\nmain \"$@\"\n")
	if !ok {
		t.Fatal("main isn't called at the end")
	}
	for name, c := range map[string]struct {
		unit, meta string
		again      bool
	}{
		"installed":        {unit, meta, true},
		"another hub":      {strings.Replace(unit, "hub.example", "other.example", 1), meta, false},
		"half installed":   {"", meta, false},
		"unreadable meta":  {unit, "{}", false},
		"another hub like": {strings.Replace(unit, "hub.example", "hub.example.org", 1), meta, false},
	} {
		dir := t.TempDir()
		for file, content := range map[string]string{"foxcompute-agent.service": c.unit, "meta.json": c.meta, "token": "tok\n"} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		script := strings.NewReplacer("/etc/foxcompute", dir, "units=/etc/systemd/system", "units="+dir).Replace(functions) + `
previous_answers || exit 3
echo "$ssh $claimable $token"
change_setting ssh '"new.example"'
change_setting logins 16
change_setting login_port 2300
`
		out, err := exec.Command("bash", "-c", script).CombinedOutput()
		if !c.again {
			if err == nil {
				t.Errorf("%s: took the answers: %s", name, out)
			}
			continue
		}
		if err != nil || string(out) != "box.example false tok\n" {
			t.Errorf("%s: %v: %s", name, err, out)
		}
		got, _ := os.ReadFile(filepath.Join(dir, "meta.json"))
		want := strings.NewReplacer("box.example", "new.example", `"logins": 0`, `"logins": 16`, `"login_port" : 1`, `"login_port" : 2300`).Replace(meta)
		if string(got) != want || !json.Valid(got) {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// A Mac from before there were claims on Macs stays only listed when it is updated.
func TestInstallAgainMac(t *testing.T) {
	functions, ok := strings.CutSuffix(installMac("https://hub.example"), "\nmain \"$@\"\n")
	if !ok {
		t.Fatal("main isn't called at the end")
	}
	for name, c := range map[string]struct{ hub, meta, want string }{
		"before claims": {"https://hub.example", "{\n  \"ssh\": \"10.0.0.1\"\n}\n", "mac tok false\n"},
		"with claims":   {"https://hub.example", "{\n  \"ssh\": \"10.0.0.1\",\n  \"claimable\": true,\n  \"logins\": 8\n}\n", "mac tok true\n"},
		"only listed":   {"https://hub.example", "{\n  \"ssh\": \"10.0.0.1\",\n  \"claimable\": false,\n  \"logins\": 0\n}\n", "mac tok false\n"},
		"another hub":   {"https://hub.example.org", "{}", ""},
	} {
		dir := t.TempDir()
		for file, content := range map[string]string{"plist": "<string>" + c.hub + "</string>\n", "meta.json": c.meta, "token": "tok\n", "name": "mac\n"} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, err := exec.Command("bash", "-c", functions+`
config=`+dir+` plist=`+dir+`/plist
previous_answers || exit 3
echo "$name $token $claimable"
`).CombinedOutput()
		if string(out) != c.want || (err != nil) != (c.want == "") {
			t.Errorf("%s: %v: %s", name, err, out)
		}
	}
}

func TestAdmin(t *testing.T) {
	e := newEnv(t)
	srv := httptest.NewServer(e.AdminHandler())
	defer srv.Close()
	do := func(user, site string) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/tokens", strings.NewReader(`{"name":"`+user+site+`"}`))
		req.Header.Set("X-Preferred-Username", user)
		req.Header.Set("Sec-Fetch-Site", site)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := do("", "same-origin"); got != http.StatusForbidden {
		t.Errorf("without a login: %d", got)
	}
	if got := do("me", "cross-site"); got != http.StatusForbidden {
		t.Errorf("from another site: %d", got)
	}
	if got := do("me", "same-origin"); got != http.StatusOK {
		t.Errorf("from the page: %d", got)
	}
}

// As a script sees it.
func TestAPI(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 16, 64, nil)
	secret, err := e.CreateToken("fennec", "me")
	if err != nil {
		t.Fatal(err)
	}
	other, err := e.CreateToken("other", "me")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.MachineHandler(t.TempDir()))
	defer srv.Close()
	do := func(token, route, body string, status int) map[string]any {
		t.Helper()
		method, path, _ := strings.Cut(route, " ")
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("%s: %d: %v", route, resp.StatusCode, err)
		}
		if resp.StatusCode != status || (status != http.StatusOK) != (out["error"] != nil) {
			t.Errorf("%s %s: %d, not %d: %v", route, body, resp.StatusCode, status, out)
		}
		return out
	}

	for _, bad := range []string{"", "wrong", agentToken} {
		do(bad, "GET /v1/compute", "", http.StatusUnauthorized)
	}
	if out := do(secret, "GET /v1/compute?node=a", "", http.StatusOK); len(out["nodes"].([]any)) != 1 {
		t.Errorf("%v", out)
	}
	do(secret, "GET /v1/compute?node=b", "", http.StatusNotFound)

	const claim = `{"agent":"x","purpose":"y","threads":4,"memory_gb":8,"no_wait":true}`
	for _, bad := range []string{"", "null", "[]", "{", `{"agent":"x"}`, strings.Replace(claim, "4", `"4"`, 1), strings.Replace(claim, "4", "4.5", 1), strings.Replace(claim, "threads", "thread", 1)} {
		do(secret, "POST /v1/claims", bad, http.StatusBadRequest)
	}
	do(secret, "POST /v1/claims", strings.Replace(claim, "4", "400", 1), http.StatusConflict)
	c := do(secret, "POST /v1/claims", claim, http.StatusOK)["claim"].(map[string]any)
	if c["state"] != "active" || c["token"] != "fennec" {
		t.Errorf("%v", c)
	}
	path := "/v1/claims/" + c["id"].(string)
	do(secret, "GET "+path+"?seconds=1", "", http.StatusOK)
	do(secret, "GET "+path+"?seconds=x", "", http.StatusBadRequest)
	do(secret, "GET "+path+"?claim_id=c-other", "", http.StatusBadRequest)
	do(secret, "POST "+path+"/renew", "", http.StatusOK)
	do(secret, "POST "+path+"/renew", `{"minutes":5}`, http.StatusOK)
	do(other, "DELETE "+path, "", http.StatusNotFound)
	if out := do(secret, "DELETE "+path, "", http.StatusOK); out["state"] != "released" {
		t.Errorf("%v", out)
	}

	if out := do(secret, "GET /v1/offers?min_threads=8&max_price_hourly=0.5&dedicated=false", "", http.StatusOK); fmt.Sprint(out["matches"]) != "1" {
		t.Errorf("%v", out)
	}
	r := do(secret, "POST /v1/servers", `{"agent":"x","reason":"y","offer_id":"cloud/big/here","name":"builder","hours":2}`, http.StatusOK)["request"].(map[string]any)
	do(secret, "GET /v1/servers/"+r["id"].(string), "", http.StatusOK)
	do(other, "DELETE /v1/servers/"+r["id"].(string), "", http.StatusNotFound)

	// The documentation has all of it, for anyone
	spec := do("", "GET /v1/openapi.json", "", http.StatusOK)
	calls := 0
	for path, methods := range spec["paths"].(map[string]any) {
		for method, call := range methods.(map[string]any) {
			calls++
			params, _ := call.(map[string]any)["parameters"].([]any)
			inPath := 0
			for _, p := range params {
				if p := p.(map[string]any); p["in"] == "path" && p["required"] == true {
					inPath++
				}
			}
			if inPath != strings.Count(path, "{") || (call.(map[string]any)["requestBody"] != nil) != (method == "post") {
				t.Errorf("%s %s: %v", method, path, call)
			}
		}
	}
	if calls != len(e.operations()) {
		t.Errorf("%d of %d operations are documented", calls, len(e.operations()))
	}
	resp, err := http.Get(srv.URL + "/v1/docs")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	page, err := io.ReadAll(resp.Body)
	if err != nil || !strings.Contains(string(page), "claim.want.threads") || !strings.HasSuffix(strings.TrimSpace(string(page)), "</html>") {
		t.Errorf("%v: %s", err, page)
	}
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// As an agent sees it, over HTTP.
func TestMCP(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 16, 64, nil)
	go func() { // its login comes after the claim
		for ctx := context.Background(); ; time.Sleep(10 * time.Millisecond) {
			if o, err := e.Orders(ctx, agentToken, "a", ""); err != nil || len(o.Claims) > 0 {
				if err == nil {
					e.machine("a", 16, 64, func(r *report.Report) {
						r.Logins = []report.Login{{Claim: o.Claims[0].Claim, HostKey: "ssh-ed25519 HOST"}}
					})
				}
				return
			}
		}
	}()
	srv := httptest.NewServer(e.MachineHandler(t.TempDir()))
	defer srv.Close()
	ctx := context.Background()
	connect := func(token string) (*mcp.ClientSession, error) {
		return mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer(token)}, DisableStandaloneSSE: true,
		}, nil)
	}
	for _, bad := range []string{"wrong", agentToken} {
		if _, err := connect(bad); err == nil {
			t.Errorf("got in with %q", bad)
		}
	}
	secret, err := e.CreateToken("fennec", "me")
	if err != nil {
		t.Fatal(err)
	}
	s, err := connect(secret)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck
	call := func(name string, args map[string]any) (map[string]any, bool) {
		t.Helper()
		r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, _ := r.StructuredContent.(map[string]any)
		return out, !r.IsError
	}
	tools, err := s.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 12 {
		t.Fatalf("%d tools, %v", len(tools.Tools), err)
	}
	for _, tool := range tools.Tools {
		in, _ := json.Marshal(tool.InputSchema)
		out, _ := json.Marshal(tool.OutputSchema)
		if !strings.Contains(string(in), `"additionalProperties":false`) {
			t.Errorf("%s takes arguments it doesn't know: %s", tool.Name, in)
		}
		// Clients that are connected would refuse the answers once there is a new field
		if !strings.Contains(string(out), `"properties"`) || strings.Contains(string(out), `"additionalProperties":false`) {
			t.Errorf("%s can't get new fields: %s", tool.Name, out)
		}
	}
	if out, ok := call("list_compute", map[string]any{}); !ok || len(out["nodes"].([]any)) != 1 {
		t.Errorf("list_compute: %v", out)
	}
	out, ok := call("claim_compute", map[string]any{"agent": "x", "purpose": "y", "threads": 4, "memory_gb": 8})
	if !ok || !strings.Contains(out["ssh"].(string), "foxcompute-1@a.example") {
		t.Errorf("claim_compute: %v", out)
	}
	id := out["claim"].(map[string]any)["id"]
	if out, ok := call("release_claim", map[string]any{"claim_id": id}); !ok || out["state"] != "released" || out["token"] != "fennec" {
		t.Errorf("release_claim: %v", out)
	}
	out, ok = call("announce_local_work", map[string]any{"agent": "x", "purpose": "y", "node": "a", "threads": 4, "memory_gb": 8})
	if !ok || out["ssh"] != nil || out["claim"].(map[string]any)["local"] != true {
		t.Errorf("announce_local_work: %v", out)
	}
	if _, ok := call("search_offers", map[string]any{"runs_arch": "sparc"}); !ok {
		t.Error("search_offers doesn't know runs_arch")
	}
	if out, ok := call("search_offers", map[string]any{"min_threads": 8}); !ok || fmt.Sprint(out["matches"]) != "1" {
		t.Errorf("search_offers: %v", out)
	}
	out, ok = call("request_server", map[string]any{"agent": "x", "reason": "y", "offer_id": "cloud/big/here", "name": "builder", "hours": 2})
	if !ok || out["request"].(map[string]any)["state"] != "pending" {
		t.Errorf("request_server: %v", out)
	}
	if _, ok := call("claim_compute", map[string]any{"agent": "x", "purpose": "y", "threads": 400, "memory_gb": 8}); ok {
		t.Error("claimed 400 threads")
	}
}
