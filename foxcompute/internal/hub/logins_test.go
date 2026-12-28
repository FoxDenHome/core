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

// A machine that could take claims stays awake, for a few minutes at a time.
func TestAwakeWhileAvailable(t *testing.T) {
	e := newEnv(t)
	hash := ""
	check := func(what string, want time.Time) {
		t.Helper()
		o, err := e.Orders(context.Background(), agentToken, "a", "")
		if err != nil || !o.AwakeUntil.Equal(want) {
			t.Errorf("%s: awake until %s, not %s: %v", what, o.AwakeUntil, want, err)
		}
		hash = o.Hash
	}
	power := func(battery bool, percent int) {
		e.machine("a", 16, 20, func(r *report.Report) {
			r.System.OnBattery, r.System.BatteryPercent = battery, &percent
		})
	}
	noon := e.now
	power(false, 100)
	check("available", noon.Add(10*time.Minute))
	before := hash
	e.now = noon.Add(4 * time.Minute)
	power(false, 100)
	check("no new orders yet", noon.Add(10*time.Minute))
	if hash != before {
		t.Error("the orders changed")
	}
	e.now = noon.Add(5 * time.Minute)
	power(false, 100)
	check("extended", noon.Add(15*time.Minute))

	power(true, 100)
	check("on battery", time.Time{})
	power(false, minBattery-1)
	check("battery low", time.Time{})
	power(false, minBattery)
	check("charged", noon.Add(15*time.Minute))

	e.set("a", false, Quiet{})
	check("disabled", time.Time{})
	e.set("a", true, Quiet{Zone: "UTC", Hours: []Hours{{From: "12:08", To: "13:00"}}})
	check("quiet soon", noon.Add(8*time.Minute))
	e.now = noon.Add(8 * time.Minute)
	power(false, 100)
	check("quiet", time.Time{})
	e.set("a", true, Quiet{})
	check("open again", noon.Add(15*time.Minute))
	e.now = e.now.Add(offlineAfter)
	check("offline", time.Time{})
}

// The machine stays awake for the longest of what is on it, with a login or without.
func TestAwakeUntil(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 16, 20, nil)
	check := func(want time.Time) {
		t.Helper()
		if o, err := e.Orders(context.Background(), agentToken, "a", ""); err != nil || !o.AwakeUntil.Equal(want) {
			t.Errorf("awake until %s, not %s: %v", o.AwakeUntil, want, err)
		}
	}
	c := e.claimOK(Want{Threads: 1, MemoryGB: 1}) // for an hour
	e.set("a", false, Quiet{})                    // so that only claims count
	check(c.Expires)
	g, err := e.Announce("t", "agent", "test", Want{Node: "a", Threads: 1, MemoryGB: 1}, 90)
	if err != nil {
		t.Fatal(err)
	}
	check(g.Claim.Expires)
	if !g.Claim.Expires.After(c.Expires) {
		t.Errorf("%s isn't after %s", g.Claim.Expires, c.Expires)
	}
	if _, err := e.Release("t", g.Claim.ID); err != nil {
		t.Fatal(err)
	}
	check(c.Expires)
}

// Work that is only announced takes its part of the machine, but gets no login.
func TestAnnounce(t *testing.T) {
	e := newEnv(t)
	e.machine("a", 16, 20, nil)
	announce := func(node string, threads int, memory float64) Granted {
		t.Helper()
		g, err := e.Announce("t", "agent", "test", Want{Node: node, Threads: threads, MemoryGB: memory}, 60)
		if err != nil {
			t.Fatal(err)
		}
		if g.Claim.State != ClaimActive || !g.Claim.Local || g.Claim.Slot != 0 || g.SSH != "" || g.Problem != "" {
			t.Errorf("%+v", g)
		}
		return g
	}
	orders := func() report.Orders {
		t.Helper()
		o, err := e.Orders(context.Background(), agentToken, "a", "")
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	c := e.claimOK(Want{Threads: 4, MemoryGB: 8, LimitMemoryGB: 20})
	g := announce("a.example.net", 8, 6)
	if g.Claim.Node != "a" || strings.Contains(g.Next, "more than is left") {
		t.Errorf("%+v", g)
	}
	if free := e.Overview().Nodes[0].Free; free != (Room{4, 6}) {
		t.Errorf("%+v free", free)
	}
	// The claim can't go into what was announced, and only it has a login
	if o := orders(); len(o.Claims) != 1 || o.Claims[0].Claim != c.ID || o.Claims[0].MemoryLimitMB != 14*1024 || o.MemoryMB != 14*1024 {
		t.Errorf("%+v", o)
	}
	waits := e.claimOK(Want{Threads: 8, MemoryGB: 1})
	if waits.State != ClaimQueued {
		t.Errorf("claimed what was announced: %+v", waits)
	}
	if got, err := e.WaitClaim(context.Background(), "t", g.Claim.ID); err != nil || !got.Local {
		t.Errorf("%+v %v", got, err)
	}
	if u := e.usageOf(6); len(u.Claims) != 2 || u.Claims[0].Local == u.Claims[1].Local {
		t.Errorf("%+v", u.Claims)
	}

	// More than there is goes through, but isn't kept quiet; claims keep what they have
	over := announce("a", 16, 100)
	if !strings.Contains(over.Next, "more than is left here (4 threads, 6.0 GB)") {
		t.Errorf("%q", over.Next)
	}
	if o := orders(); o.Claims[0].MemoryLimitMB != 8*1024 || o.MemoryMB != 8*1024 {
		t.Errorf("%+v", o)
	}
	for _, id := range []string{over.Claim.ID, g.Claim.ID} {
		if _, err := e.Release("t", id); err != nil {
			t.Fatal(err)
		}
	}
	if o := orders(); len(o.Claims) != 2 || o.Claims[1].Claim != waits.ID {
		t.Errorf("still waits after the release: %+v", o)
	}

	for _, w := range []Want{{Node: "unknown", Threads: 1, MemoryGB: 1}, {Threads: 1, MemoryGB: 1}, {Node: "a", MemoryGB: 1}, {Node: "a", Threads: 1}} {
		if _, err := e.Announce("t", "agent", "test", w, 0); err == nil {
			t.Errorf("took %+v", w)
		}
	}
}

// Whether claims could go there doesn't matter for what runs there anyway.
func TestAnnounceWhereClaimsCantGo(t *testing.T) {
	e := newEnv(t)
	e.machine("listed", 8, 16, func(r *report.Report) { r.Meta.Logins = 0 })
	e.machine("disabled", 8, 16, nil)
	e.set("disabled", false, Quiet{})
	e.machine("quiet", 8, 16, nil)
	e.set("quiet", true, Quiet{Zone: "UTC", Hours: []Hours{{From: "11:00", To: "13:00"}}})
	e.machine("alone", 8, 16, nil)
	e.claimOK(Want{Node: "alone", Threads: 1, MemoryGB: 1, Exclusive: true})
	for node, says := range map[string]string{"listed": "", "disabled": "", "quiet": "quiet hours until", "alone": "for themselves"} {
		g, err := e.Announce("t", "agent", "test", Want{Node: node, Threads: 2, MemoryGB: 2}, 60)
		if err != nil || !strings.Contains(g.Next, says) {
			t.Fatalf("%s: %+v %v", node, g, err)
		}
		e.now = e.now.Add(time.Second)
		c, err := e.Renew("t", g.Claim.ID, 120)
		if err != nil || !c.Expires.Equal(e.now.Add(2*time.Hour)) {
			t.Errorf("%s: %+v %v", node, c, err)
		}
		if g := e.granted(c); g.SSH != "" || !strings.HasPrefix(g.Next, "Announced") {
			t.Errorf("%s: %+v", node, g)
		}
	}
}
