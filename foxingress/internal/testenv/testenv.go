// Package testenv provides an in-process foxIngress instance for end-to-end
// tests: it generates a real config file, loads it through the real config
// parser, and starts the real listeners on ephemeral loopback ports.
//
// The config package keeps its state in package-level globals, so an Env takes
// over process-wide state. Tests using it must not call t.Parallel.
package testenv

import (
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
	"github.com/FoxDenHome/core/foxingress/conn/reg"
	"gopkg.in/yaml.v3"
)

// BackendRef is where one protocol of one host should be routed.
type BackendRef struct {
	Host            string
	Port            int
	ProxyProtocol   bool
	HostPassthrough bool
}

// Host is one entry in the generated `hosts:` map. A nil protocol field means
// that protocol is not configured for this host.
type Host struct {
	// Match is the hostname to match: an exact name, a `_.example.com`
	// wildcard, or config.HOST_DEFAULT.
	Match string
	HTTP  *BackendRef
	HTTPS *BackendRef
	QUIC  *BackendRef
}

// Env is a running foxIngress instance.
type Env struct {
	t         *testing.T
	listeners map[config.BackendProtocol]conn.Listener
}

func (b *BackendRef) encode() map[string]any {
	if b == nil {
		return nil
	}
	out := map[string]any{
		"host": b.Host,
		"port": b.Port,
	}
	if b.ProxyProtocol {
		out["proxyProtocol"] = true
	}
	if b.HostPassthrough {
		out["hostPassthrough"] = true
	}
	return out
}

// WriteConfig renders hosts into a foxIngress config file and returns its path.
func WriteConfig(t *testing.T, hosts []Host) string {
	t.Helper()

	hostMap := make(map[string]any, len(hosts))
	for _, h := range hosts {
		entry := map[string]any{}
		if v := h.HTTP.encode(); v != nil {
			entry["http"] = v
		}
		if v := h.HTTPS.encode(); v != nil {
			entry["https"] = v
		}
		if v := h.QUIC.encode(); v != nil {
			entry["quic"] = v
		}
		hostMap[h.Match] = entry
	}

	doc := map[string]any{
		"listeners": map[string]any{
			// Port 0: the real bound port is read back from the listener.
			"http":  "127.0.0.1:0",
			"https": "127.0.0.1:0",
			"quic":  "127.0.0.1:0",
		},
		"hosts": hostMap,
	}

	raw, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal test config: %v", err)
	}

	path := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write test config: %v", err)
	}
	return path
}

// Start loads a generated config and brings up a listener for every protocol
// that has at least one backend configured. Listeners are closed on cleanup.
func Start(t *testing.T, hosts ...Host) *Env {
	t.Helper()

	captureLogs(t)

	t.Setenv("CONFIG_FILE", WriteConfig(t, hosts))
	config.Load()

	e := &Env{
		t:         t,
		listeners: make(map[config.BackendProtocol]conn.Listener),
	}

	for proto, addr := range map[config.BackendProtocol]string{
		config.PROTO_HTTP:  config.GetHTTPAddr(),
		config.PROTO_HTTPS: config.GetHTTPSAddr(),
		config.PROTO_QUIC:  config.GetQUICAddr(),
	} {
		if addr == "" {
			// No backends for this protocol, so foxIngress would not
			// listen for it either.
			continue
		}

		listener, err := reg.GetListenerForProto(addr, proto, nil)
		if err != nil {
			t.Fatalf("start %s listener: %v", proto.String(), err)
		}
		e.listeners[proto] = listener

		go listener.Start()
		t.Cleanup(func() {
			_ = e.listeners[proto].Close()
		})
	}

	return e
}

// Restart hands every listener and its connections over to a new one, as a
// restart of foxIngress does by way of systemd.
func (e *Env) Restart() {
	e.t.Helper()

	for proto, old := range e.listeners {
		state, err := old.Handoff()
		if err != nil {
			e.t.Fatalf("hand off %s listener: %v", proto.String(), err)
		}
		listener, err := reg.GetListenerForProto(state.Addr, proto, state)
		if err != nil {
			e.t.Fatalf("take over %s listener: %v", proto.String(), err)
		}
		if listener.Addr().String() != old.Addr().String() {
			e.t.Fatalf("%s listener moved from %s to %s", proto.String(), old.Addr(), listener.Addr())
		}
		e.listeners[proto] = listener
		go listener.Start()
	}
}

// Addr returns the address the listener for proto is bound to.
func (e *Env) Addr(proto config.BackendProtocol) string {
	e.t.Helper()

	listener, ok := e.listeners[proto]
	if !ok {
		e.t.Fatalf("no %s listener started", proto.String())
	}
	return listener.Addr().String()
}

// Dial opens a TCP connection to the listener for proto.
func (e *Env) Dial(proto config.BackendProtocol) net.Conn {
	e.t.Helper()

	c, err := net.Dial("tcp", e.Addr(proto))
	if err != nil {
		e.t.Fatalf("dial %s listener: %v", proto.String(), err)
	}
	e.t.Cleanup(func() {
		_ = c.Close()
	})
	return c
}

// testLogWriter forwards the production code's log output to t.Log, and drops
// it once the test is over so that stray goroutines cannot panic on a finished
// testing.T.
type testLogWriter struct {
	mu   sync.Mutex
	t    *testing.T
	done bool
}

func (w *testLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.done {
		w.t.Logf("foxIngress: %s", p)
	}
	return len(p), nil
}

func captureLogs(t *testing.T) {
	t.Helper()

	w := &testLogWriter{t: t}
	flags := log.Flags()
	log.SetOutput(w)
	log.SetFlags(0)

	t.Cleanup(func() {
		w.mu.Lock()
		w.done = true
		w.mu.Unlock()

		log.SetOutput(os.Stderr)
		log.SetFlags(flags)
	})
}
