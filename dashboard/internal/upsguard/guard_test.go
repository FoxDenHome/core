package upsguard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTOTP(t *testing.T) {
	// RFC 6238, appendix B, SHA-256
	secret := []byte("12345678901234567890123456789012")
	for at, want := range map[int64]string{59: "46119246", 1111111109: "68084774", 20000000000: "77737706"} {
		if got := totp(secret, time.Unix(at, 0), 8); got != want {
			t.Errorf("totp at %d = %s, want %s", at, got, want)
		}
	}
	if got := totp(secret, time.Unix(59, 0), challengeDigits); len(got) != 10 || !strings.HasSuffix(got, "46119246") {
		t.Errorf("10 digits: %s", got)
	}
}

type fakeRemote struct {
	sent []string
	fail bool
}

func (f *fakeRemote) Ping(context.Context, *Console) error { return nil }
func (f *fakeRemote) Shutdown(_ context.Context, c *Console, dryRun bool) error {
	if dryRun {
		return errors.New("unexpected dry run")
	}
	if f.fail {
		return errors.New("unreachable")
	}
	f.sent = append(f.sent, c.Name)
	return nil
}

func battery(on, left time.Duration) Reading {
	return Reading{OnBattery: true, For: on, Runtime: left, HasRuntime: true}
}

func TestStep(t *testing.T) {
	line := Reading{Runtime: time.Minute, HasRuntime: true, For: time.Hour}
	unreadable := Reading{Depleted: true}
	for name, tc := range map[string]struct {
		readings []Reading
		want     []string
	}{
		"line power never":       {[]Reading{line, line, line, line}, nil},
		"short outage":           {[]Reading{battery(time.Minute, 20*time.Minute), battery(2*time.Minute, 20*time.Minute), line}, nil},
		"needs confirming":       {[]Reading{battery(1, time.Minute), battery(1, time.Minute), battery(1, 20*time.Minute), battery(1, time.Minute), battery(1, time.Minute)}, nil},
		"nvr after its time":     {slices.Repeat([]Reading{battery(5*time.Minute, 20*time.Minute)}, 6), []string{"nvr"}},
		"nvr on runtime":         {slices.Repeat([]Reading{battery(1, 10*time.Minute)}, 3), []string{"nvr"}},
		"router last":            {slices.Repeat([]Reading{battery(1, 3*time.Minute)}, 5), []string{"nvr", "router"}},
		"unreadable resets":      {[]Reading{battery(1, 1), battery(1, 1), unreadable, battery(1, 1), battery(1, 1)}, nil},
		"unreadable never":       {slices.Repeat([]Reading{unreadable}, 10), nil},
		"no runtime":             {slices.Repeat([]Reading{{OnBattery: true}}, 5), nil},
		"depleted":               {slices.Repeat([]Reading{{OnBattery: true, Depleted: true}}, 3), []string{"nvr", "router"}},
		"again after line power": {slices.Concat(slices.Repeat([]Reading{battery(1, 10*time.Minute)}, 3), []Reading{line}, slices.Repeat([]Reading{battery(1, 10*time.Minute)}, 3)), []string{"nvr", "nvr"}},
	} {
		t.Run(name, func(t *testing.T) {
			remote := &fakeRemote{}
			i := 0
			g := &Guard{
				Remote:  remote,
				Confirm: 3,
				Consoles: []*Console{
					{Name: "nvr", OnBattery: Duration(5 * time.Minute), Runtime: Duration(10 * time.Minute)},
					{Name: "router", Runtime: Duration(3 * time.Minute)},
				},
				Read: func(context.Context) (Reading, error) {
					r := tc.readings[i]
					if r == unreadable {
						return Reading{}, errors.New("timeout")
					}
					return r, nil
				},
			}
			for i = range tc.readings {
				g.Step(t.Context())
			}
			if !slices.Equal(remote.sent, tc.want) {
				t.Errorf("shut down %v, want %v", remote.sent, tc.want)
			}
		})
	}
}

func TestStepRetries(t *testing.T) {
	remote := &fakeRemote{fail: true}
	g := &Guard{
		Remote: remote, Confirm: 1, Consoles: []*Console{{Name: "nvr", Runtime: Duration(time.Hour)}},
		Read: func(context.Context) (Reading, error) { return battery(1, 1), nil },
	}
	g.Step(t.Context())
	remote.fail = false
	g.Step(t.Context())
	g.Step(t.Context())
	if len(remote.sent) != 1 {
		t.Errorf("sent %v", remote.sent)
	}
}

func TestClient(t *testing.T) {
	const upsMAC = "002085DB92BA"
	var dryRuns []bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get(challengeHeader)
		ok := false
		// As the console does: one period either way
		for d := -1; d <= 1; d++ {
			at := time.Now().Add(time.Duration(d) * challengePeriod * time.Second)
			ok = ok || got == totp([]byte("secret:"+upsMAC), at, challengeDigits)
		}
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Path == pathPing && r.ContentLength != 0 {
			t.Errorf("ping with a body of %d bytes", r.ContentLength)
		}
		if r.URL.Path == pathShutdown {
			var body struct {
				DryRun bool `json:"dryRun"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			dryRuns = append(dryRuns, body.DryRun)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	mac, err := NormalizeMAC("00:20:85:db:92:ba")
	if err != nil || mac != upsMAC {
		t.Fatalf("NormalizeMAC: %q, %v", mac, err)
	}
	c := &Client{UPSMAC: mac}
	con := &Console{URL: "https://nvr.invalid", Address: srv.Listener.Addr().String(), Token: "secret"}
	if err := c.Ping(t.Context(), con); err != nil {
		t.Errorf("ping: %v", err)
	}
	if err := c.Shutdown(t.Context(), con, true); err != nil {
		t.Errorf("shutdown: %v", err)
	}
	if !slices.Equal(dryRuns, []bool{true}) {
		t.Errorf("dry runs: %v", dryRuns)
	}
	con.Token = "other"
	if err := c.Ping(t.Context(), con); !errors.Is(err, ErrNotPaired) {
		t.Errorf("wrong token: %v", err)
	}
	// The password must not go to a console without a valid certificate
	if err := c.Pair(t.Context(), con, "owner", "password"); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("pair over an untrusted certificate: %v", err)
	}
}
