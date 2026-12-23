package upsguard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

type fakePower struct {
	state  OutletState
	err    error
	cycled int
}

func (f *fakePower) Outlet(context.Context, *Outlet) (OutletState, error) { return f.state, f.err }
func (f *fakePower) Cycle(context.Context, *Outlet) error {
	f.cycled++
	return errors.New("the answer got lost")
}

func TestRestore(t *testing.T) {
	charged := Reading{Charge: 80, HasCharge: true}
	off := OutletState{On: true, Watts: 2}
	for name, tc := range map[string]struct {
		ups      Reading
		outlet   OutletState
		err      error
		notDown  bool
		battery  bool
		up       func(minute int) bool
		cycled   int
		stateEnd string
	}{
		"cycled once":             {ups: charged, outlet: off, cycled: 1, stateEnd: stateCycled},
		"not shut down by us":     {ups: charged, outlet: off, notDown: true},
		"on battery":              {ups: charged, outlet: off, battery: true, stateEnd: stateOff},
		"low battery":             {ups: Reading{Charge: 20, HasCharge: true}, outlet: off, stateEnd: stateOff},
		"unknown charge":          {outlet: off, stateEnd: stateOff},
		"draws power":             {ups: charged, outlet: OutletState{On: true, Watts: 37}, stateEnd: stateOff},
		"outlet turned off":       {ups: charged, stateEnd: stateOff},
		"unreadable outlet":       {ups: charged, outlet: off, err: errors.New("no"), stateEnd: stateOff},
		"came back by itself":     {ups: charged, outlet: off, up: func(m int) bool { return m >= 5 }},
		"still shutting down":     {ups: charged, outlet: off, up: func(m int) bool { return m < 3 }, cycled: 1, stateEnd: stateCycled},
		"back after being cycled": {ups: charged, outlet: off, up: func(m int) bool { return m >= 15 }, cycled: 1},
		"answers now and then":    {ups: charged, outlet: off, up: func(m int) bool { return m%5 == 0 }, stateEnd: stateOff},
	} {
		t.Run(name, func(t *testing.T) {
			con := &Console{Name: "nvr", Outlet: &Outlet{Index: 12, OffWatts: 10}}
			power := &fakePower{state: tc.outlet, err: tc.err}
			path := filepath.Join(t.TempDir(), "state.json")
			minute := 0
			start := func() *Restorer {
				r := &Restorer{
					Consoles: []*Console{con}, Power: power, Path: path, After: 10 * time.Minute, MinCharge: 50,
					Answers: func(context.Context, *Console) bool { return tc.up != nil && tc.up(minute) },
				}
				if err := r.Load(); err != nil {
					t.Fatal(err)
				}
				return r
			}
			if !tc.notDown {
				start().Down(con)
			}
			// As a restart would: only the file is left
			r := start()
			began := time.Now()
			line := began
			if tc.battery {
				line = time.Time{}
			}
			for ; minute < 60; minute++ {
				if minute == 30 {
					r = start()
				}
				r.Step(t.Context(), began.Add(time.Duration(minute)*time.Minute), line, tc.ups)
				if minute < 10 && power.cycled > 0 {
					t.Fatalf("cycled after %d minutes", minute)
				}
			}
			if power.cycled != tc.cycled {
				t.Errorf("cycled %d times, want %d", power.cycled, tc.cycled)
			}
			if got := start().state(con); got != tc.stateEnd {
				t.Errorf("state %q, want %q", got, tc.stateEnd)
			}
		})
	}
}

// Only a console that took the shutdown is turned back on.
func TestStepRemembers(t *testing.T) {
	con := &Console{Name: "nvr", Runtime: Duration(time.Hour), Outlet: &Outlet{Index: 12}}
	remote := &fakeRemote{fail: true}
	r := &Restorer{Consoles: []*Console{con}, Path: filepath.Join(t.TempDir(), "state.json")}
	reading, readErr := battery(1, 1), error(nil)
	g := &Guard{
		Remote: remote, Confirm: 1, Consoles: r.Consoles, Restorer: r,
		Read: func(context.Context) (Reading, error) { return reading, readErr },
	}
	g.Step(t.Context())
	if got := r.state(con); got != "" {
		t.Errorf("state %q after a failed shutdown", got)
	}
	remote.fail = false
	g.Step(t.Context())
	if got := r.state(con); got != stateOff {
		t.Errorf("state %q after a shutdown", got)
	}
	if !g.lineSince.IsZero() {
		t.Error("line power while on battery")
	}
	reading = Reading{}
	g.Step(t.Context())
	if g.lineSince.IsZero() {
		t.Error("no line power")
	}
	readErr = errors.New("timeout")
	g.Step(t.Context())
	if !g.lineSince.IsZero() {
		t.Error("line power while the UPS is unreadable")
	}
}

func TestController(t *testing.T) {
	role, logins, valid := "admin", 0, ""
	var commands []string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/auth/login", func(w http.ResponseWriter, _ *http.Request) {
		logins++
		valid = "session" + string(rune('0'+logins))
		http.SetCookie(w, &http.Cookie{Name: "TOKEN", Value: valid, Path: "/"})
		w.Header().Set("X-CSRF-Token", "csrf")
	})
	api := func(h func(r *http.Request) string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if c, err := r.Cookie("TOKEN"); err != nil || c.Value != valid || r.Header.Get("X-CSRF-Token") != "csrf" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[` + h(r) + `]}`))
		}
	}
	mux.HandleFunc("GET /proxy/network/api/s/default/self", api(func(*http.Request) string {
		return `{"site_role":"` + role + `"}`
	}))
	mux.HandleFunc("GET /proxy/network/api/s/default/stat/device/70:a7:41:f8:13:09", api(func(*http.Request) string {
		return `{"state":1,"outlet_table":[{"index":11,"relay_state":true},{"index":12,"name":"nvr","relay_state":true,"outlet_power":"37.4"}]}`
	}))
	mux.HandleFunc("POST /proxy/network/api/s/default/cmd/devmgr", api(func(r *http.Request) string {
		var body json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		commands = append(commands, string(body))
		return ""
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := &Controller{URL: srv.URL, Address: srv.Listener.Addr().String(), Site: "default", Username: "upsguard", Password: "x"}
	nvr := &Outlet{MAC: "70:A7:41:F8:13:09", Index: 12}
	got, err := c.Outlet(t.Context(), nvr)
	if want := (OutletState{Name: "nvr", On: true, Watts: 37.4}); err != nil || got != want {
		t.Errorf("outlet: %+v, %v", got, err)
	}
	valid = "expired"
	if err := c.Cycle(t.Context(), nvr); err != nil {
		t.Errorf("cycle: %v", err)
	}
	if want := `{"cmd":"outlet-ctl","mac":"70:a7:41:f8:13:09","outlet_table":[{"index":12}]}`; len(commands) != 1 || commands[0] != want {
		t.Errorf("sent %v, want %s", commands, want)
	}
	if logins != 2 {
		t.Errorf("%d logins", logins)
	}
	if err := c.Cycle(t.Context(), &Outlet{MAC: nvr.MAC}); err == nil || len(commands) != 1 {
		t.Errorf("cycled without an outlet: %v", err)
	}
	for _, o := range []*Outlet{{MAC: nvr.MAC, Index: 11}, {MAC: nvr.MAC, Index: 13}} {
		if _, err := c.Outlet(t.Context(), o); err == nil {
			t.Errorf("no error for outlet %d", o.Index)
		}
	}
	role = "readonly"
	if _, err := c.Outlet(t.Context(), nvr); err == nil {
		t.Error("no error for a view-only user")
	}
}
