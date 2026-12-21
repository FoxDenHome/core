package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type fakeCaves struct {
	status int
	answer string
	got    map[string]string
	user   string
	key    string
}

func (f *fakeCaves) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.user, f.key, _ = r.BasicAuth()
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &f.got)
	w.WriteHeader(f.status)
	_, _ = io.WriteString(w, f.answer)
}

func setup(t *testing.T, caves *fakeCaves) *httptest.Server {
	t.Helper()
	api := httptest.NewServer(caves)
	t.Cleanup(api.Close)
	s := &shortener{
		api:    api.URL,
		user:   "fox",
		key:    "secret",
		client: api.Client(),
		now:    func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) },
	}
	mux := http.NewServeMux()
	mux.Handle("/shorturl", s)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, srv *httptest.Server, query string, proto string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/shorturl"+query, nil)
	req.Host = "circuitjs.doridian.net"
	if proto != "" {
		req.Header.Set("X-Forwarded-Proto", proto)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if ct := res.Header.Get("Content-Type"); ct[:10] != "text/plain" {
		t.Errorf("Content-Type %q", ct)
	}
	return res.StatusCode, string(body)
}

func TestShortens(t *testing.T) {
	caves := &fakeCaves{status: 200, answer: `{"url":"https://f0x.es/abc"}`}
	srv := setup(t, caves)
	// A "+" stays a "+", %-escapes are decoded
	status, body := get(t, srv, "?x=1&v=%3Fctz%3DCQ+AgjOBWA&v=second", "https")
	if status != 200 || body != "https://f0x.es/abc" {
		t.Fatalf("got %d %q", status, body)
	}
	if want := "https://circuitjs.doridian.net/circuitjs.html?ctz=CQ+AgjOBWA"; caves.got["target"] != want {
		t.Errorf("target %q, want %q", caves.got["target"], want)
	}
	if want := "2026-12-31T10:00:00.000Z"; caves.got["expires_at"] != want {
		t.Errorf("expires_at %q, want %q", caves.got["expires_at"], want)
	}
	if caves.user != "fox" || caves.key != "secret" {
		t.Errorf("auth %q:%q", caves.user, caves.key)
	}
}

func TestPlainHTTP(t *testing.T) {
	caves := &fakeCaves{status: 200, answer: `{"url":"u"}`}
	srv := setup(t, caves)
	if status, _ := get(t, srv, "?v=%3Fx", ""); status != 200 {
		t.Fatalf("status %d", status)
	}
	if want := "http://circuitjs.doridian.net/circuitjs.html?x"; caves.got["target"] != want {
		t.Errorf("target %q, want %q", caves.got["target"], want)
	}
}

func TestBadRequests(t *testing.T) {
	srv := setup(t, &fakeCaves{status: 200, answer: `{"url":"u"}`})
	for _, query := range []string{"", "?v=", "?w=1", "?v=%zz"} {
		if status, body := get(t, srv, query, "https"); status != 400 || body != "Missing or empty 'v' parameter\n" {
			t.Errorf("%q: got %d %q", query, status, body)
		}
	}
}

func TestFoxCavesErrors(t *testing.T) {
	for _, caves := range []*fakeCaves{
		{status: 403, answer: `{"message":"nope"}`},
		{status: 502, answer: `garbage`},
		{status: 200, answer: `garbage`},
		{status: 200, answer: `{}`},
	} {
		srv := setup(t, caves)
		if status, body := get(t, srv, "?v=%3Fx", "https"); status != 500 || body != "Internal Server Error\n" {
			t.Errorf("%d %q: got %d %q", caves.status, caves.answer, status, body)
		}
	}
}
