package e2e

import (
	"crypto/tls"
	"net"
	"testing"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/internal/testenv"
)

// TestHTTPSRoutesBySNI is the load-bearing TLS test: foxIngress never
// terminates TLS, it sniffs the ClientHello and replays it verbatim. A
// handshake that completes at the backend is proof the replay was byte exact.
func TestHTTPSRoutesBySNI(t *testing.T) {
	alpha := testenv.StartTLSBackend(t, "alpha", false, "alpha.example.com")
	beta := testenv.StartTLSBackend(t, "beta", false, "beta.example.com")

	env := testenv.Start(t,
		testenv.Host{Match: "alpha.example.com", HTTPS: alpha.Ref()},
		testenv.Host{Match: "beta.example.com", HTTPS: beta.Ref()},
	)
	listenAddr := env.Addr(config.PROTO_HTTPS)

	if got := get(t, alpha.Client(t, listenAddr), "https://alpha.example.com/one"); got != "alpha|/one" {
		t.Errorf("alpha.example.com routed to %q, want %q", got, "alpha|/one")
	}
	if got := get(t, beta.Client(t, listenAddr), "https://beta.example.com/two"); got != "beta|/two" {
		t.Errorf("beta.example.com routed to %q, want %q", got, "beta|/two")
	}

	if names := alpha.Hosts(); len(names) != 1 || names[0] != "alpha.example.com" {
		t.Errorf("alpha backend saw SNI %q, want [alpha.example.com]", names)
	}
	if names := beta.Hosts(); len(names) != 1 || names[0] != "beta.example.com" {
		t.Errorf("beta backend saw SNI %q, want [beta.example.com]", names)
	}
}

func TestHTTPSWildcardAndDefault(t *testing.T) {
	wild := testenv.StartTLSBackend(t, "wild", false, "other.example.com", "a.b.example.com")
	fallback := testenv.StartTLSBackend(t, "fallback", false, "somewhere.else.net")

	env := testenv.Start(t,
		testenv.Host{Match: "_.example.com", HTTPS: wild.Ref()},
		testenv.Host{Match: config.HOST_DEFAULT, HTTPS: fallback.Ref()},
	)
	listenAddr := env.Addr(config.PROTO_HTTPS)

	for _, tc := range []struct {
		host    string
		want    string
		backend *testenv.TLSBackend
	}{
		{"other.example.com", "wild", wild},
		{"a.b.example.com", "wild", wild},
		{"somewhere.else.net", "fallback", fallback},
	} {
		got := get(t, tc.backend.Client(t, listenAddr), "https://"+tc.host+"/p")
		if want := tc.want + "|/p"; got != want {
			t.Errorf("%s routed to %q, want %q", tc.host, got, want)
		}
	}
}

func TestHTTPSUnknownSNIIsDropped(t *testing.T) {
	only := testenv.StartTLSBackend(t, "only", false, "known.example.com")

	env := testenv.Start(t,
		testenv.Host{Match: "known.example.com", HTTPS: only.Ref()},
	)

	mustFail(t, only.Client(t, env.Addr(config.PROTO_HTTPS)), "https://unknown.example.com/p")

	if names := only.Hosts(); len(names) != 0 {
		t.Errorf("backend was reached for an unrouted SNI: %q", names)
	}
}

func TestHTTPSProxyProtocol(t *testing.T) {
	backend := testenv.StartTLSBackend(t, "pp", true, "pp.example.com")

	ref := backend.Ref()
	ref.ProxyProtocol = true

	env := testenv.Start(t,
		testenv.Host{Match: "pp.example.com", HTTPS: ref},
	)
	listenAddr := env.Addr(config.PROTO_HTTPS)

	if got := get(t, backend.Client(t, listenAddr), "https://pp.example.com/p"); got != "pp|/p" {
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
	if got, want := hdr.Dest.String(), listenAddr; got != want {
		t.Errorf("PROXY destination = %s, want the listener address %s", got, want)
	}
	if !hdr.Source.Addr().IsLoopback() || hdr.Source.Port() == 0 {
		t.Errorf("PROXY source = %s, want a loopback address with an ephemeral port", hdr.Source)
	}

	// The PROXY header must be stripped before the ClientHello, or the
	// handshake above would not have completed and the SNI would be lost.
	if names := backend.Hosts(); len(names) != 1 || names[0] != "pp.example.com" {
		t.Errorf("backend saw SNI %q, want [pp.example.com]", names)
	}
}

// TestHTTPSNonTLSClientIsDropped checks that garbage on the HTTPS listener is
// rejected rather than forwarded.
func TestHTTPSNonTLSClientIsDropped(t *testing.T) {
	backend := testenv.StartTLSBackend(t, "only", false, "known.example.com")

	env := testenv.Start(t,
		testenv.Host{Match: "known.example.com", HTTPS: backend.Ref()},
	)

	c, err := net.Dial("tcp", env.Addr(config.PROTO_HTTPS))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() {
		_ = c.Close()
	}()

	if _, err := c.Write([]byte("GET / HTTP/1.1\r\nHost: known.example.com\r\n\r\n")); err != nil {
		t.Fatalf("write: %v", err)
	}

	// foxIngress should close the connection without dialing a backend.
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Error("expected the connection to be closed, but read succeeded")
	}
	if names := backend.Hosts(); len(names) != 0 {
		t.Errorf("backend was reached by a non-TLS client: %q", names)
	}
}

// TestHTTPSSessionResumptionStillRoutes guards the case where a resumed
// handshake carries a session ticket, making the ClientHello materially
// different from a fresh one.
func TestHTTPSSessionResumptionStillRoutes(t *testing.T) {
	backend := testenv.StartTLSBackend(t, "resume", false, "resume.example.com")

	env := testenv.Start(t,
		testenv.Host{Match: "resume.example.com", HTTPS: backend.Ref()},
	)
	listenAddr := env.Addr(config.PROTO_HTTPS)

	cfg := &tls.Config{
		RootCAs:            backend.RootCAs(),
		ServerName:         "resume.example.com",
		ClientSessionCache: tls.NewLRUClientSessionCache(4),
		MinVersion:         tls.VersionTLS12,
	}

	for i := range 3 {
		c, err := tls.Dial("tcp", listenAddr, cfg)
		if err != nil {
			t.Fatalf("handshake %d: %v", i, err)
		}
		if err := c.Handshake(); err != nil {
			t.Fatalf("handshake %d: %v", i, err)
		}
		_ = c.Close()
	}

	if names := backend.Hosts(); len(names) != 3 {
		t.Errorf("backend saw %d handshakes (%q), want 3", len(names), names)
	}
}
