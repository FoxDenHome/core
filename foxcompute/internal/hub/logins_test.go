package hub

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

func withLogins(l ...report.Login) func(*report.Report) {
	return func(r *report.Report) {
		r.Meta.Logins, r.Meta.LoginPort, r.Logins = 2, 2300, l
	}
}

func TestLimits(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 16, 20, nil)
	e.keep("a", 0, 4)
	const gb = 1024
	check := func(want ...int) {
		t.Helper()
		o, err := e.Orders(context.Background(), agentToken, "a", "")
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, c := range o.Claims {
			got = append(got, c.MemoryLimitMB)
			if c.MemoryMaxMB > 2*c.MemoryMB || c.MemoryMaxMB > c.MemoryLimitMB {
				t.Errorf("an older foxcompute-logins refuses %+v", c)
			}
		}
		if !slices.Equal(got, want) || o.MemoryMB != 16*gb {
			t.Errorf("%v, not %v (of %d)", got, want, o.MemoryMB)
		}
	}
	one := e.claimOK(Want{Threads: 1, MemoryGB: 8})
	if one.Want.LimitThreads != 1.5 || one.Want.LimitMemoryGB != 10 {
		t.Errorf("%+v", one.Want)
	}
	check(10 * gb)
	// Both can have what nobody requested, but nothing that somebody did
	e.claimOK(Want{Threads: 1, MemoryGB: 2, LimitThreads: 100, LimitMemoryGB: 100})
	check(10*gb, 8*gb)
	three := e.claimOK(Want{Threads: 14, MemoryGB: 6, LimitThreads: 14, LimitMemoryGB: 6})
	if three.State != ClaimActive {
		t.Errorf("limits take room: %+v", three)
	}
	check(8*gb, 2*gb, 6*gb)
	o, err := e.Orders(context.Background(), agentToken, "a", "")
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][2]int{{150, 500}, {1600, 875}, {1400, 625}} {
		if c := o.Claims[i]; c.CPULimitPercent != want[0] || c.OOMScoreAdjust != want[1] {
			t.Errorf("%+v, not %v", c, want)
		}
	}
	if c := e.claimOK(Want{Threads: 1, MemoryGB: 1}); c.State != ClaimQueued {
		t.Errorf("requested twice: %+v", c)
	} else if _, err := e.Release("t", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Release("t", three.ID); err != nil {
		t.Fatal(err)
	}
	check(10*gb, 8*gb)
	for _, w := range []Want{{Threads: 2, MemoryGB: 1, LimitThreads: 1}, {Threads: 1, MemoryGB: 2, LimitMemoryGB: 1}, {Threads: 1, MemoryGB: 1, LimitMemoryGB: -1}} {
		if _, err := e.Claim("t", "agent", "test", w, 0, true, ""); err == nil {
			t.Errorf("took %+v", w)
		}
	}
}

// Memory a claim uses beyond its request is still there for others to request.
func TestBurstsLockNobodyOut(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 16, 64, nil)
	e.claimOK(Want{Threads: 1, MemoryGB: 8, LimitMemoryGB: 64})
	using := func(claim, available float64) {
		e.machine("a", 16, 64, func(r *report.Report) {
			r.Memory.AvailableGB, r.ClaimMemoryGB = available, map[int]float64{1: claim}
		})
	}
	free := func() float64 { return e.Overview().Nodes[0].Free.MemoryGB }
	using(50, 14)
	if got := free(); got != 56 {
		t.Errorf("%v GB free", got)
	}
	using(4, 14) // something else uses it
	if got := free(); got != 14 {
		t.Errorf("%v GB free", got)
	}
}

func TestLogins(t *testing.T) {
	e := newEnv(t)
	e.RefreshKeys()
	e.machine("a", 16, 64, withLogins())
	orders := func(hash string) report.Orders {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		o, err := e.Orders(ctx, agentToken, "a", hash)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	none := orders("")
	if none.Hash == "" || len(none.Claims) != 0 {
		t.Errorf("%+v", none)
	}
	key := "ssh-ed25519 BBBB"
	one, err := e.Claim("t", "agent", "test", Want{Threads: 2, MemoryGB: 1.5}, 60, true, key+" me@here\n")
	if err != nil {
		t.Fatal(err)
	}
	two := e.claimOK(Want{Threads: 1, MemoryGB: 1})
	three := e.claimOK(Want{Threads: 1, MemoryGB: 1})
	if one.Slot != 1 || two.Slot != 2 || three.State != ClaimQueued {
		t.Errorf("%+v %+v %+v", one, two, three)
	}
	o := orders(none.Hash)
	if len(o.Claims) != 2 || o.Claims[0].Claim != one.ID || o.Claims[0].MemoryMB != 1536 || !o.Claims[0].Expires.Equal(one.Expires) ||
		strings.Join(o.Claims[0].Keys, ",") != "ssh-ed25519 AAAA,"+key || len(o.Claims[1].Keys) != 1 {
		t.Errorf("%+v", o)
	}

	if g := e.granted(one); g.SSH != "" || !strings.Contains(g.Next, "wait_for_claim") {
		t.Errorf("a login that isn't there yet: %+v", g)
	}
	e.machine("a", 16, 64, withLogins(report.Login{Claim: one.ID, HostKey: "ssh-ed25519 HOST"}, report.Login{Claim: two.ID, Error: "broken"}))
	if c, err := e.WaitClaim(context.Background(), "t", one.ID); err != nil || c.State != ClaimActive {
		t.Errorf("%+v %v", c, err)
	}
	if g := e.granted(one); g.SSH != "ssh -p 2301 -o HostKeyAlias="+one.ID+" -o VerifyHostKeyDNS=no foxcompute-1@a.example" || g.KnownHosts != one.ID+" ssh-ed25519 HOST" {
		t.Errorf("%+v", g)
	}
	if g := e.granted(two); g.SSH != "" || !strings.Contains(g.Next, "broken") || !strings.Contains(g.Problem, "broken") {
		t.Errorf("%+v", g)
	}

	// Without logins there are no claims, whoever switches it on
	e.machine("listed", 64, 512, func(r *report.Report) { r.Meta.Logins = 0 })
	e.set("listed", true, Quiet{})
	if _, err := e.Claim("t", "agent", "test", Want{Threads: 1, MemoryGB: 1, Node: "listed"}, 0, true, ""); err == nil {
		t.Error("a claim on a machine that makes no logins")
	}

	// Disabling it leaves them, until a person ends them
	e.set("a", false, Quiet{})
	if o := orders(""); len(o.Claims) != 2 {
		t.Errorf("%+v", o)
	}
	for _, c := range []Claim{one, two} {
		if _, err := e.Release("", c.ID); err != nil {
			t.Fatal(err)
		}
	}
	if o := orders(o.Hash); len(o.Claims) != 0 {
		t.Errorf("%+v", o)
	}

	if _, err := e.Orders(context.Background(), "wrong", "a", ""); err == nil {
		t.Error("orders without the token")
	}
	if _, err := e.Orders(context.Background(), agentToken, "unknown", ""); err == nil {
		t.Error("an unknown machine is told to end everything")
	}
	for _, bad := range []string{"nonsense", `command="x" ssh-ed25519 AAAA`, "ssh-ed25519 AAAA\nssh-ed25519 BBBB", "ssh-ed25519 AA;AA"} {
		if _, err := e.Claim("t", "agent", "test", Want{Threads: 1, MemoryGB: 1}, 0, true, bad); err == nil {
			t.Errorf("took the key %q", bad)
		}
	}
}

func TestUntrusted(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 16, 64, nil)
	w := Want{Threads: 1, MemoryGB: 1, Untrusted: true}
	if _, err := e.Claim("t", "agent", "test", w, 0, true, ""); err == nil {
		t.Error("a machine that can't do it took the claim")
	}
	logins := func(l ...report.Login) {
		e.machine("a", 16, 64, func(r *report.Report) { r.Meta.CanUntrusted, r.Logins = true, l })
	}
	logins()
	if err := e.SetUntrusted("a", false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Claim("t", "agent", "test", w, 0, true, ""); err == nil {
		t.Error("claimed a machine where people don't want it")
	}
	if n := e.Overview().Nodes[0]; n.Untrusted || !n.CanUntrusted {
		t.Errorf("%+v", n)
	}
	if err := e.SetUntrusted("a", true); err != nil {
		t.Fatal(err)
	}
	c := e.claimOK(w)
	if o, err := e.Orders(context.Background(), agentToken, "a", ""); err != nil || !o.Claims[0].Untrusted {
		t.Errorf("%+v %v", o, err)
	}
	// It has to confirm it, or nobody gets the login
	logins(report.Login{Claim: c.ID, HostKey: "ssh-ed25519 HOST"})
	if g := e.granted(c); g.SSH != "" || g.Problem == "" {
		t.Errorf("%+v", g)
	}
	logins(report.Login{Claim: c.ID, HostKey: "ssh-ed25519 HOST", Untrusted: true})
	if g := e.granted(c); g.SSH == "" || g.Problem != "" {
		t.Errorf("%+v", g)
	}
}
