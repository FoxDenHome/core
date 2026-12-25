package hub

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

const zone = "America/Los_Angeles" // 8 hours behind UTC in winter

func night(days ...time.Weekday) Quiet {
	return Quiet{Zone: zone, Hours: []Hours{{From: "22:00", To: "08:00", Days: days}}}
}

func TestQuiet(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		name  string
		q     Quiet
		now   string
		quiet bool
		until string
	}{
		{"day", night(), "2026-12-23T12:00:00-08:00", false, "2026-12-23T22:00:00-08:00"},
		{"start", night(), "2026-12-23T22:00:00-08:00", true, "2026-12-24T08:00:00-08:00"},
		{"after midnight", night(), "2026-12-24T03:00:00-08:00", true, "2026-12-24T08:00:00-08:00"},
		{"end", night(), "2026-12-24T08:00:00-08:00", false, "2026-12-24T22:00:00-08:00"},
		{"a night belongs to the day it starts on", night(time.Friday), "2026-12-26T03:00:00-08:00", true, "2026-12-26T08:00:00-08:00"},
		{"other days", night(time.Friday), "2026-12-24T03:00:00-08:00", false, "2026-12-25T22:00:00-08:00"},
		{"clocks go forward", night(), "2026-03-08T01:00:00-08:00", true, "2026-03-08T08:00:00-07:00"},
		{"adjoining hours are one", Quiet{Zone: zone, Hours: []Hours{{From: "08:00", To: "09:30"}, {From: "22:00", To: "08:00"}}}, "2026-12-24T03:00:00-08:00", true, "2026-12-24T09:30:00-08:00"},
	} {
		if quiet, until := c.q.at(at(c.now)); quiet != c.quiet || !until.Equal(at(c.until)) {
			t.Errorf("%s: %v until %v", c.name, quiet, until)
		}
	}
	if quiet, until := (Quiet{}).at(time.Now()); quiet || !until.IsZero() {
		t.Error("quiet without hours")
	}
	if l := night().longest(at("2026-12-23T12:00:00-08:00")); l != 14*time.Hour {
		t.Errorf("open for %v", l)
	}
	for _, bad := range []Quiet{
		{Zone: "Nowhere", Hours: night().Hours}, {Hours: night().Hours},
		{Zone: zone, Hours: []Hours{{From: "25:00", To: "08:00"}}},
		{Zone: zone, Hours: []Hours{{From: "08:00", To: "08:00"}}},
		{Zone: zone, Hours: []Hours{{From: "22:00", To: "08:00", Days: []time.Weekday{7}}}},
	} {
		if bad.check() == nil {
			t.Errorf("took %+v", bad)
		}
	}
}

func (e *env) set(node string, enabled bool, q Quiet) {
	e.t.Helper()
	if err := e.SetNode(node, Settings{Enabled: &enabled, Quiet: q}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) claimNow(id string) Claim {
	e.t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	c, err := e.claim("", id)
	if err != nil {
		e.t.Fatal(err)
	}
	return *c
}

func TestEnableDisable(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 8, 8, nil)
	c := e.claimOK(Want{Threads: 1, MemoryGB: 1})
	e.set("a", false, Quiet{})
	e.Tick()
	if got := e.claimNow(c.ID); got.State != ClaimActive || !got.Expires.Equal(c.Expires) {
		t.Errorf("disabling ended or changed a claim: %+v", got)
	}
	if _, err := e.Renew("t", c.ID, 300); err == nil || !e.claimNow(c.ID).Expires.Equal(c.Expires) {
		t.Errorf("renewed on a disabled machine: %v", err)
	}
	e.open(e.cfg.StateFile) // it stays so
	e.machine("a", 8, 8, nil)
	if _, err := e.Claim("t", "agent", "test", Want{Threads: 1, MemoryGB: 1}, 0, true, ""); err == nil {
		t.Error("claimed a disabled machine")
	}
	e.machine("new", 8, 8, nil)
	if c := e.claimOK(Want{Threads: 1, MemoryGB: 1}); c.Node != "new" {
		t.Errorf("a new machine takes no claims: %+v", c)
	}
	e.machine("a", 8, 8, func(r *report.Report) { r.Meta.Logins = 0 })
	if got := e.claimNow(c.ID); got.State != ClaimExpired {
		t.Errorf("a claim without a login goes on: %+v", got)
	}
}

func TestClaimsKeepQuietHours(t *testing.T) {
	e := newEnv(t)
	e.now = time.Date(2026, 12, 24, 5, 0, 0, 0, time.UTC) // 21:00, an hour before
	quietAt := e.now.Add(time.Hour)
	e.machine("a", 8, 8, nil)
	early, err := e.Claim("t", "agent", "test", Want{Threads: 1, MemoryGB: 1}, 180, true, "")
	if err != nil {
		t.Fatal(err)
	}
	e.set("a", true, night())
	if got := e.claimNow(early.ID); got.State != ClaimActive || !got.Expires.Equal(early.Expires) {
		t.Errorf("quiet hours changed a claim from before: %+v", got)
	}
	e.machine("a", 8, 8, func(r *report.Report) {
		r.Logins = []report.Login{{Claim: early.ID, HostKey: "ssh-ed25519 HOST"}}
	})
	if g := e.granted(e.claimNow(early.ID)); !strings.Contains(g.Next, "quiet hours") {
		t.Errorf("%+v", g)
	}
	if c, err := e.Renew("t", early.ID, 300); err != nil || !c.Expires.Equal(early.Expires) {
		t.Errorf("renewed further into the night: %+v %v", c, err)
	}
	short, err := e.Claim("t", "agent", "test", Want{Threads: 1, MemoryGB: 1}, 30, true, "")
	if err != nil || short.State != ClaimActive {
		t.Fatalf("%+v %v", short, err)
	}
	if c, err := e.Renew("t", short.ID, 300); err != nil || !c.Expires.Equal(quietAt) {
		t.Errorf("renewed into the night: %+v %v", c, err)
	}
	late, err := e.Claim("t", "agent", "test", Want{Threads: 1, MemoryGB: 1}, 90, true, "")
	if err != nil || late.State != ClaimQueued {
		t.Errorf("%+v %v", late, err)
	}
	if _, err := e.Claim("t", "agent", "test", Want{Threads: 1, MemoryGB: 1}, 15*60, true, ""); err == nil {
		t.Error("queued a claim that is longer than any day")
	}
	e.now = quietAt
	e.Tick()
	if got := e.claimNow(early.ID); got.State != ClaimActive {
		t.Errorf("quiet hours ended a claim from before: %+v", got)
	}
	if _, err := e.Renew("t", early.ID, 300); err == nil {
		t.Error("renewed in quiet hours")
	}
	e.now = early.Expires
	e.Tick()
	if got := e.claimNow(early.ID); got.State != ClaimExpired {
		t.Errorf("%+v", got)
	}
	e.now = quietAt.Add(10 * time.Hour)
	e.machine("a", 8, 8, nil)
	if got := e.claimNow(late.ID); got.State != ClaimActive {
		t.Errorf("not started in the morning: %+v", got)
	}
}

func TestDescription(t *testing.T) {
	e := newEnv(t)
	const old = `{"nodes":{"a":{"seen":"2026-12-23T12:00:00Z","report":{"hostname":"a"}},"b":{"seen":"2026-12-23T12:00:00Z","report":{"hostname":"b"}},
		"r":{"seen":"2026-12-23T12:00:00Z","report":{"hostname":"r"},"rental":"s-1"}},"settings":{"a":{"enabled":false,"description":"old a"},"b":{"description":"old b"}}}`
	if err := os.WriteFile(e.cfg.StateFile, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	e.open(e.cfg.StateFile)
	check := func(name, want string) {
		t.Helper()
		for _, n := range e.Overview().Nodes {
			if n.Name == name {
				if n.Description != want {
					t.Errorf("%s: %q, not %q", name, n.Description, want)
				}
				return
			}
		}
		t.Errorf("no %s", name)
	}
	check("a", "old a")
	check("r", "") // its rental is gone
	if s := e.settings("a"); s.Enabled == nil || *s.Enabled {
		t.Error("lost the other settings")
	}

	var r report.Report
	if err := json.Unmarshal([]byte(`{"hostname":"a","meta":{"description":"mine"}}`), &r); err != nil {
		t.Fatal(err)
	}
	if err := e.Report(agentToken, r); err != nil {
		t.Fatal(err)
	}
	check("a", "old a")

	srv := httptest.NewServer(e.AdminHandler())
	defer srv.Close()
	set := func(name, text string) int {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"description": text})
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/nodes/"+name+"/description", bytes.NewReader(body))
		req.Header.Set("X-Preferred-Username", "me")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := set("a", " new "); got != http.StatusOK {
		t.Error(got)
	}
	if set("gone", "x") == http.StatusOK || set("a", strings.Repeat("x", 1001)) == http.StatusOK {
		t.Error("took a bad one")
	}
	e.set("a", true, Quiet{}) // leaves it alone
	if got := set("b", ""); got != http.StatusOK {
		t.Error(got)
	}
	e.open(e.cfg.StateFile)
	check("a", "new")
	check("b", "") // doesn't come back
}

func TestReserve(t *testing.T) {
	e := newEnv(t)
	const old = `{"nodes":{"a":{"seen":"2026-12-23T12:00:00Z","report":{"hostname":"a","cpu":{"threads":16},"memory":{"total_gb":64}}},
		"zero":{"seen":"2026-12-23T12:00:00Z","report":{"hostname":"zero","cpu":{"threads":16},"memory":{"total_gb":64}}}},
		"settings":{"a":{"reserve":{"threads":3,"memory_gb":5.5}},"zero":{"reserve":{"threads":0,"memory_gb":0}}}}`
	if err := os.WriteFile(e.cfg.StateFile, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	e.open(e.cfg.StateFile)
	check := func(name string, threads int, memory float64) {
		t.Helper()
		for _, n := range e.Overview().Nodes {
			if n.Name == name && n.Reserve != (Reserve{threads, memory}) {
				t.Errorf("%s: %+v", name, n.Reserve)
			}
		}
	}
	check("a", 3, 5.5)
	check("zero", 0, 0)

	// One that nobody set
	r := report.Report{Hostname: "new", CPU: report.CPU{Threads: 4}, Memory: report.Memory{TotalGB: 15.5}}
	if err := e.Report(agentToken, r); err != nil {
		t.Fatal(err)
	}
	check("new", 1, 3)

	e.machine("a", 16, 64, nil)
	check("a", 3, 5.5)
	e.set("a", true, Quiet{}) // leaves it alone
	if err := e.SetDescription("a", "x"); err != nil {
		t.Fatal(err)
	}
	check("a", 3, 5.5)
	for _, bad := range []Reserve{{-1, 0}, {17, 0}, {0, -1}, {0, 65}} {
		if e.SetReserve("a", bad) == nil {
			t.Errorf("took %+v", bad)
		}
	}
	if e.SetReserve("gone", Reserve{}) == nil {
		t.Error("took one for no machine")
	}

	// Raising it takes nothing from what runs, and lowering it lets in what waits
	e.keep("a", 8, 32)
	c := e.claimOK(Want{Node: "a", Threads: 8, MemoryGB: 32})
	waits := e.claimOK(Want{Node: "a", Threads: 8, MemoryGB: 16})
	e.keep("a", 16, 60)
	o, err := e.Orders(t.Context(), agentToken, "a", "")
	if err != nil {
		t.Fatal(err)
	}
	if o.MemoryMB != 32*1024 || len(o.Claims) != 1 || o.Claims[0].MemoryLimitMB != 32*1024 || e.claimNow(c.ID).State != ClaimActive {
		t.Errorf("%+v", o)
	}
	if got := e.claimNow(waits.ID); got.State != ClaimQueued {
		t.Errorf("%+v", got)
	}
	e.keep("a", 0, 0)
	if got := e.claimNow(waits.ID); got.State != ClaimActive {
		t.Errorf("%+v", got)
	}
	e.open(e.cfg.StateFile)
	check("a", 0, 0)
	check("zero", 0, 0)

	srv := httptest.NewServer(e.AdminHandler())
	defer srv.Close()
	for body, want := range map[string]int{`{"reserve":{"threads":1,"memory_gb":2.5}}`: http.StatusOK, `{}`: http.StatusConflict} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/nodes/a/reserve", strings.NewReader(body))
		req.Header.Set("X-Preferred-Username", "me")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d", body, resp.StatusCode)
		}
	}
	check("a", 1, 2.5)
}

func TestAdoptMeta(t *testing.T) {
	e := newEnv(t)
	// As it was when machines reported their own. icefox was updated before the hub
	const old = `{"nodes":{
		"icefox":{"report":{"hostname":"icefox","meta":{"claimable":false,"priority":1,"logins":16}}},
		"capefox":{"report":{"hostname":"capefox","meta":{"claimable":false,"priority":1,"logins":16}}},
		"fennec":{"report":{"hostname":"fennec","meta":{"claimable":true,"priority":0.7,"logins":16}}},
		"edited":{"report":{"hostname":"edited","meta":{"claimable":false,"priority":2,"logins":16}}},
		"forced":{"report":{"hostname":"forced","meta":{"claimable":false,"priority":1,"logins":16}}}},
		"settings":{"forced":{"enabled":true},"fennec":{"description":"d"}}}`
	if err := os.WriteFile(e.cfg.StateFile, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	e.open(e.cfg.StateFile)
	check := func(name string, enabled bool, priority float64, untrusted bool) {
		t.Helper()
		e.machine(name, 8, 8, func(r *report.Report) { r.Meta.CanUntrusted = true })
		for _, n := range e.Overview().Nodes {
			if n.Name == name && (n.Claimable != enabled || n.Priority != priority || n.Untrusted != untrusted) {
				t.Errorf("%s: %v %v %v", name, n.Claimable, n.Priority, n.Untrusted)
			}
		}
	}
	check("icefox", true, 0.3, false)
	check("capefox", false, 1, true)
	check("fennec", true, 0.7, true)
	check("edited", false, 2, true)
	check("forced", true, 1, true)
	if e.settings("fennec").Description != "d" {
		t.Error("lost the description")
	}

	// What people set after that stays
	e.set("capefox", true, Quiet{})
	for name, p := range map[string]float64{"icefox": 1, "fennec": 3} {
		if err := e.SetPriority(name, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.SetUntrusted("icefox", true); err != nil {
		t.Fatal(err)
	}
	e.set("icefox", true, Quiet{}) // leaves the others alone
	e.open(e.cfg.StateFile)
	check("icefox", true, 1, true)
	check("capefox", true, 1, true)
	check("fennec", true, 3, true)
	if c := e.claimOK(Want{Threads: 1, MemoryGB: 1}); c.Node != "fennec" {
		t.Errorf("picked %s", c.Node)
	}
	for _, bad := range []float64{0, -1, 101, math.NaN()} {
		if e.SetPriority("fennec", bad) == nil {
			t.Errorf("took %v", bad)
		}
	}
	if e.SetPriority("gone", 1) == nil || e.SetUntrusted("gone", true) == nil {
		t.Error("took one for no machine")
	}
}

func TestMachineSettingsAPI(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 8, 8, func(r *report.Report) { r.Meta.CanUntrusted = true })
	srv := httptest.NewServer(e.AdminHandler())
	defer srv.Close()
	for _, c := range []struct {
		path, body string
		ok         bool
	}{
		{"priority", `{"priority":0.5}`, true},
		{"priority", `{}`, false},
		{"untrusted", `{"untrusted":false}`, true},
		{"untrusted", `{}`, false},
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/nodes/a/"+c.path, strings.NewReader(c.body))
		req.Header.Set("X-Preferred-Username", "me")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if (resp.StatusCode == http.StatusOK) != c.ok {
			t.Errorf("%s %s: %d", c.path, c.body, resp.StatusCode)
		}
	}
	if n := e.Overview().Nodes[0]; n.Priority != 0.5 || n.Untrusted || !n.Claimable {
		t.Errorf("%+v", n)
	}
}
