package testenv

import (
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"
)

// recorder collects what a backend observed, for assertions after the fact.
type recorder struct {
	mu      sync.Mutex
	proxies []*ProxyHeader
	hosts   []string
	errs    []error
}

func (r *recorder) addProxy(h *ProxyHeader) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.proxies = append(r.proxies, h)
}

func (r *recorder) addHost(h string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hosts = append(r.hosts, h)
}

func (r *recorder) addErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, err)
}

// ProxyHeaders returns the PROXY protocol headers received so far.
func (r *recorder) ProxyHeaders() []*ProxyHeader {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*ProxyHeader(nil), r.proxies...)
}

// Hosts returns the hostnames observed so far: the Host header for HTTP
// backends, the SNI server name for TLS backends.
func (r *recorder) Hosts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.hosts...)
}

// Errors returns errors the backend hit while handling connections.
func (r *recorder) Errors() []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]error(nil), r.errs...)
}

// proxyStripListener consumes a PROXY protocol v2 header from the front of
// every accepted connection, so that the wrapped server sees only the payload.
type proxyStripListener struct {
	net.Listener
	rec *recorder
}

func (l *proxyStripListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}

		hdr, err := ParseProxyHeader(c)
		if err != nil {
			l.rec.addErr(fmt.Errorf("backend: %w", err))
			_ = c.Close()
			continue
		}
		l.rec.addProxy(hdr)
		return c, nil
	}
}

func splitHostPort(t *testing.T, addr net.Addr) (string, int) {
	t.Helper()

	host, portStr, err := net.SplitHostPort(addr.String())
	if err != nil {
		t.Fatalf("split backend address %q: %v", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse backend port %q: %v", portStr, err)
	}
	return host, port
}

// TCPBackend is an origin server reached over TCP.
type TCPBackend struct {
	recorder
	host string
	port int
}

// Ref points a config entry at this backend.
func (b *TCPBackend) Ref() *BackendRef {
	return &BackendRef{Host: b.host, Port: b.port}
}

// Addr is the backend's listening address.
func (b *TCPBackend) Addr() string {
	return net.JoinHostPort(b.host, strconv.Itoa(b.port))
}

// StartHTTPBackend starts a plaintext HTTP origin. It records the Host header
// of every request, and answers with a body of "<host>:<request body>" so that
// tests can tell backends apart and confirm the body round-tripped.
func StartHTTPBackend(t *testing.T, name string, proxyProtocol bool) *TCPBackend {
	t.Helper()

	b := &TCPBackend{}
	ln := listenLoopback(t)
	b.host, b.port = splitHostPort(t, ln.Addr())

	serveLn := ln
	if proxyProtocol {
		serveLn = &proxyStripListener{Listener: ln, rec: &b.recorder}
	}

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b.addHost(r.Host)
			w.Header().Set("X-Backend", name)
			_, _ = fmt.Fprintf(w, "%s|%s", name, r.URL.Path)
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	serveAndClose(t, srv, serveLn)

	return b
}

func listenLoopback(t *testing.T) net.Listener {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for test backend: %v", err)
	}
	return ln
}

func serveAndClose(t *testing.T, srv *http.Server, ln net.Listener) {
	t.Helper()

	go func() {
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
	})
}
