package e2e

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/internal/testenv"
)

func TestHTTPRoutesByHostHeader(t *testing.T) {
	alpha := testenv.StartHTTPBackend(t, "alpha", false)
	beta := testenv.StartHTTPBackend(t, "beta", false)

	env := testenv.Start(t,
		testenv.Host{Match: "alpha.example.com", HTTP: alpha.Ref()},
		testenv.Host{Match: "beta.example.com", HTTP: beta.Ref()},
	)
	client := httpClientVia(env.Addr(config.PROTO_HTTP))

	if got := get(t, client, "http://alpha.example.com/one"); got != "alpha|/one" {
		t.Errorf("alpha.example.com routed to %q, want %q", got, "alpha|/one")
	}
	if got := get(t, client, "http://beta.example.com/two"); got != "beta|/two" {
		t.Errorf("beta.example.com routed to %q, want %q", got, "beta|/two")
	}

	// The Host header must survive the hop untouched, since the backend is
	// very likely doing its own virtual-host dispatch on it.
	if hosts := alpha.Hosts(); len(hosts) != 1 || hosts[0] != "alpha.example.com" {
		t.Errorf("alpha backend saw Host headers %q, want [alpha.example.com]", hosts)
	}
	if hosts := beta.Hosts(); len(hosts) != 1 || hosts[0] != "beta.example.com" {
		t.Errorf("beta backend saw Host headers %q, want [beta.example.com]", hosts)
	}
}

func TestHTTPWildcardAndDefault(t *testing.T) {
	wild := testenv.StartHTTPBackend(t, "wild", false)
	fallback := testenv.StartHTTPBackend(t, "fallback", false)
	exact := testenv.StartHTTPBackend(t, "exact", false)

	env := testenv.Start(t,
		testenv.Host{Match: "_.example.com", HTTP: wild.Ref()},
		testenv.Host{Match: "exact.example.com", HTTP: exact.Ref()},
		testenv.Host{Match: config.HOST_DEFAULT, HTTP: fallback.Ref()},
	)
	client := httpClientVia(env.Addr(config.PROTO_HTTP))

	for _, tc := range []struct {
		host string
		want string
	}{
		{"exact.example.com", "exact"},     // exact match wins over the wildcard
		{"other.example.com", "wild"},      // wildcard match
		{"a.b.example.com", "wild"},        // wildcard matches recursively
		{"somewhere.else.net", "fallback"}, // nothing matches, so the default
	} {
		got := get(t, client, "http://"+tc.host+"/p")
		if want := tc.want + "|/p"; got != want {
			t.Errorf("%s routed to %q, want %q", tc.host, got, want)
		}
	}
}

func TestHTTPUnknownHostIsDropped(t *testing.T) {
	only := testenv.StartHTTPBackend(t, "only", false)

	env := testenv.Start(t,
		testenv.Host{Match: "known.example.com", HTTP: only.Ref()},
	)
	client := httpClientVia(env.Addr(config.PROTO_HTTP))

	mustFail(t, client, "http://unknown.example.com/p")

	if hosts := only.Hosts(); len(hosts) != 0 {
		t.Errorf("backend was reached for an unrouted host: %q", hosts)
	}
}

func TestHTTPProxyProtocol(t *testing.T) {
	backend := testenv.StartHTTPBackend(t, "pp", true)

	ref := backend.Ref()
	ref.ProxyProtocol = true

	env := testenv.Start(t,
		testenv.Host{Match: "pp.example.com", HTTP: ref},
	)
	listenAddr := env.Addr(config.PROTO_HTTP)
	client := httpClientVia(listenAddr)

	if got := get(t, client, "http://pp.example.com/p"); got != "pp|/p" {
		t.Fatalf("body %q, want %q", got, "pp|/p")
	}

	headers := backend.ProxyHeaders()
	if len(headers) != 1 {
		t.Fatalf("backend saw %d PROXY headers, want 1 (errors: %v)", len(headers), backend.Errors())
	}
	hdr := headers[0]

	if hdr.Transport != 0x01 {
		t.Errorf("PROXY transport = 0x%02x, want 0x01 (STREAM)", hdr.Transport)
	}

	// The destination must be the listener the client actually reached,
	// and the source must be the client's own address.
	if got, want := hdr.Dest.String(), listenAddr; got != want {
		t.Errorf("PROXY destination = %s, want the listener address %s", got, want)
	}
	if !hdr.Source.Addr().IsLoopback() {
		t.Errorf("PROXY source = %s, want a loopback address", hdr.Source)
	}
	if hdr.Source.Port() == 0 {
		t.Errorf("PROXY source port is zero, want the client's ephemeral port")
	}
}

func TestHTTPHostPassthrough(t *testing.T) {
	backend := testenv.StartHTTPBackend(t, "passthrough", false)

	// Host is deliberately an address that would fail to connect: with
	// hostPassthrough the proxy must dial the sniffed hostname instead.
	ref := backend.Ref()
	ref.Host = "192.0.2.1"
	ref.HostPassthrough = true

	env := testenv.Start(t,
		testenv.Host{Match: "localhost", HTTP: ref},
	)
	client := httpClientVia(env.Addr(config.PROTO_HTTP))

	if got := get(t, client, "http://localhost/p"); got != "passthrough|/p" {
		t.Errorf("body %q, want %q", got, "passthrough|/p")
	}
}

// TestHTTPLargeBodyBothDirections drives enough data through the connection to
// leave the sniffed header behind and exercise the splice path in both
// directions.
func TestHTTPLargeBodyBothDirections(t *testing.T) {
	const size = 4 << 20 // 4 MiB

	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("generate payload: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		_ = ln.Close()
	})

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if !bytes.Equal(body, payload) {
				http.Error(w, fmt.Sprintf("backend received %d bytes, want %d", len(body), len(payload)), http.StatusBadRequest)
				return
			}
			_, _ = w.Write(body)
		}),
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
	})

	host, port := addrParts(t, ln.Addr().String())
	env := testenv.Start(t, testenv.Host{
		Match: "big.example.com",
		HTTP:  &testenv.BackendRef{Host: host, Port: port},
	})

	client := httpClientVia(env.Addr(config.PROTO_HTTP))
	resp, err := client.Post("http://big.example.com/upload", "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(got)))
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("echoed body differs: got %d bytes, want %d", len(got), len(payload))
	}
}
