package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

func (e *env) busy(name string, cpu float64, gpu *int) {
	e.t.Helper()
	e.machine(name, 16, 64, func(r *report.Report) {
		r.Load.CPUPercent = cpu
		r.Memory.AvailableGB = 48
		if gpu != nil {
			r.GPUs = []report.GPU{{Name: "old"}, {Name: "new", BusyPercent: gpu}}
		}
	})
}

func (e *env) usageOf(hours int) Usage {
	e.t.Helper()
	u, err := e.Usage(hours)
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

func TestUsageAverages(t *testing.T) {
	e := newEnv(t)
	half := 50
	e.busy("a", 10, &half)
	e.now = e.now.Add(time.Minute)
	e.busy("a", 30, &half)
	e.busy("b", 5, nil)
	check := func(when string) {
		t.Helper()
		u := e.usageOf(6)
		if len(u.Nodes) != 2 || u.Nodes[0].Name != "a" || u.Step != 120 {
			t.Fatalf("%s: %+v", when, u)
		}
		a, b := u.Nodes[0], u.Nodes[1]
		i := int(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC).Sub(u.From).Seconds()) / u.Step
		if a.CPU[i] == nil || *a.CPU[i] != 20 || *a.CPUPeak[i] != 30 || *a.MemoryGB[i] != 16 || *a.GPU[i] != 50 || a.Threads != 16 || a.TotalGB != 64 {
			t.Errorf("%s: %+v", when, a)
		}
		if a.CPU[i-1] != nil || a.CPUPeak[i-1] != nil {
			t.Errorf("%s: a number from before it reported", when)
		}
		if b.GPU != nil {
			t.Errorf("%s: b has no GPU: %v", when, b.GPU)
		}
	}
	check("while it goes on")
	e.now = e.now.Add(10 * time.Minute)
	e.Tick()
	if len(e.usage.open) != 0 {
		t.Error("samples of machines that are off stay open")
	}
	check("when it is over")
	e.open(e.cfg.StateFile)
	check("after a restart")
}

func TestUsageKeepsWhatStopsMidway(t *testing.T) {
	e := newEnv(t)
	e.busy("a", 10, nil)
	e.Close()
	e.open(e.cfg.StateFile)
	e.busy("a", 30, nil)
	u := e.usageOf(6)
	if cpu := u.Nodes[0].CPU[len(u.Nodes[0].CPU)-1]; cpu == nil || *cpu != 20 {
		t.Errorf("not both halves: %v", cpu)
	}
}

func TestUsagePoints(t *testing.T) {
	e := newEnv(t)
	e.now = e.now.Add(77 * time.Second)
	e.busy("a", 10, nil)
	for _, hours := range []int{1, 6, 24, 168, 720} {
		u := e.usageOf(hours)
		if n := len(u.Nodes[0].CPU); n > maxPoints+1 || u.Nodes[0].CPU[n-1] == nil {
			t.Errorf("%d hours: %d points, the last %v", hours, n, u.Nodes[0].CPU[n-1])
		}
	}
	for _, hours := range []int{0, -1, 721} {
		if _, err := e.Usage(hours); err == nil {
			t.Errorf("%d hours are fine", hours)
		}
	}
}

func TestUsageClaims(t *testing.T) {
	e := newEnv(t)
	e.busy("a", 10, nil)
	first := e.claimOK(Want{Threads: 16, MemoryGB: 8})
	waits := e.claimOK(Want{Threads: 16, MemoryGB: 4}) // queued
	never := e.claimOK(Want{Threads: 16, MemoryGB: 4})
	if _, err := e.Release("t", never.ID); err != nil {
		t.Fatal(err)
	}
	if u := e.usageOf(6); len(u.Claims) != 1 || u.Claims[0].ID != first.ID || !u.Claims[0].End.IsZero() {
		t.Fatalf("only the first runs: %+v", u.Claims)
	}
	e.now = e.now.Add(30 * time.Second)
	if _, err := e.Release("t", first.ID); err != nil {
		t.Fatal(err)
	}
	started := e.now
	check := func(when string) {
		t.Helper()
		u := e.usageOf(72)
		if len(u.Claims) != 2 || u.Claims[0].ID != first.ID || !u.Claims[0].End.Equal(started) ||
			u.Claims[1].ID != waits.ID || !u.Claims[1].Start.Equal(started) || u.Claims[1].Threads != 16 {
			t.Errorf("%s: %+v", when, u.Claims)
		}
	}
	check("at once")
	// The state forgets them, the usage doesn't
	e.now = e.now.Add(2 * time.Hour)
	e.Tick()
	e.now = e.now.Add(26 * time.Hour)
	e.Tick()
	if len(e.st.Claims) != 0 {
		t.Fatalf("still in the state: %+v", e.st.Claims)
	}
	check("a day later")
	e.open(e.cfg.StateFile)
	check("after a restart")
	if u := e.usageOf(6); len(u.Claims) != 0 {
		t.Errorf("older than what was asked for: %+v", u.Claims)
	}
}

func TestUsageFiles(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(filepath.Dir(e.cfg.StateFile), "usage")
	e.busy("a", 10, nil)
	e.Close()
	old := filepath.Join(dir, "2026-12-23.jsonl")
	f, err := os.OpenFile(old, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(`{"sample":{"node":"a","ti`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	e.open(e.cfg.StateFile) // a line cut off by a crash is no reason to stop
	if u := e.usageOf(6); len(u.Nodes) != 1 {
		t.Errorf("the lines before are gone: %+v", u)
	}
	e.now = e.now.Add(keepUsage + 24*time.Hour)
	e.busy("b", 10, nil)
	e.Close()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the old file is still there: %v", err)
	}
	if u := e.usageOf(720); len(u.Nodes) != 1 || u.Nodes[0].Name != "b" {
		t.Errorf("not only the new machine: %+v", u.Nodes)
	}
}

func TestUsageAPI(t *testing.T) {
	e := newEnv(t)
	e.busy("a", 10, nil)
	srv := httptest.NewServer(e.AdminHandler())
	defer srv.Close()
	get := func(query, user string) (int, Usage) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/usage"+query, nil)
		req.Header.Set("X-Preferred-Username", user)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck
		var u Usage
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode, u
	}
	if code, u := get("?hours=24", "me"); code != http.StatusOK || len(u.Nodes) != 1 || u.Step != 240 {
		t.Errorf("%d: %+v", code, u)
	}
	if code, _ := get("?hours=24", ""); code != http.StatusForbidden {
		t.Errorf("without a login: %d", code)
	}
	if code, _ := get("", "me"); code != http.StatusBadRequest {
		t.Errorf("without hours: %d", code)
	}
}
