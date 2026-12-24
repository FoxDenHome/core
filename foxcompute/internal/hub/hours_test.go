package hub

import (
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
	if got := e.claimNow(c.ID); got.State != ClaimExpired || got.Message != "a: disabled" {
		t.Errorf("%+v", got)
	}
	e.open(e.cfg.StateFile) // it stays so
	e.machine("a", 8, 8, nil)
	if _, err := e.Claim("t", "agent", "test", Want{Threads: 1, MemoryGB: 1}, 0, true, ""); err == nil {
		t.Error("claimed a disabled machine")
	}
	e.machine("laptop", 8, 8, func(r *report.Report) { r.Meta.Claimable = false })
	e.set("laptop", true, Quiet{})
	if c := e.claimOK(Want{Threads: 1, MemoryGB: 1}); c.Node != "laptop" {
		t.Errorf("a person's word doesn't count over the config: %+v", c)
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
	if got := e.claimNow(early.ID); got.State != ClaimActive || !got.Expires.Equal(quietAt) {
		t.Errorf("a claim from before goes on into the night: %+v", got)
	}
	e.machine("a", 8, 8, func(r *report.Report) {
		r.Logins = []report.Login{{Claim: early.ID, HostKey: "ssh-ed25519 HOST"}}
	})
	if g := e.granted(e.claimNow(early.ID)); !strings.Contains(g.Next, "quiet hours") {
		t.Errorf("%+v", g)
	}
	if c, err := e.Renew("t", early.ID, 300); err != nil || !c.Expires.Equal(quietAt) {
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
	if got := e.claimNow(early.ID); got.State != ClaimExpired {
		t.Errorf("%+v", got)
	}
	e.now = quietAt.Add(10 * time.Hour)
	e.machine("a", 8, 8, nil)
	if got := e.claimNow(late.ID); got.State != ClaimActive {
		t.Errorf("not started in the morning: %+v", got)
	}
}
