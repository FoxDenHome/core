package e2e

import (
	"net"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
	"github.com/FoxDenHome/core/foxingress/internal/testenv"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// The metric vectors are process-global and accumulate across tests, but every
// test gets its own ephemeral listener port, so the listener label keeps each
// test's series to itself.

// metricValue reads the current value of a single counter or gauge child.
func metricValue(t *testing.T, m prometheus.Metric) float64 {
	t.Helper()

	var out dto.Metric
	if err := m.Write(&out); err != nil {
		t.Fatalf("read metric: %v", err)
	}
	switch {
	case out.Counter != nil:
		return out.Counter.GetValue()
	case out.Gauge != nil:
		return out.Gauge.GetValue()
	default:
		t.Fatalf("metric is neither a counter nor a gauge")
		return 0
	}
}

// eventually polls until cond holds or the deadline passes.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestMetricsCountTCPConnections(t *testing.T) {
	backend := testenv.StartHTTPBackend(t, "metrics", false)
	ref := backend.Ref()

	env := testenv.Start(t, testenv.Host{Match: "metrics.example.com", HTTP: ref})
	listenAddr := env.Addr(config.PROTO_HTTP)
	client := httpClientVia(listenAddr)

	const requests = 3
	for range requests {
		if got := get(t, client, "http://metrics.example.com/p"); got != "metrics|/p" {
			t.Fatalf("body %q", got)
		}
	}

	backendLabel := net.JoinHostPort(ref.Host, itoa(ref.Port))

	raw := metricValue(t, conn.RawConnectionsTotal.WithLabelValues("HTTP", "TCP", listenAddr))
	if raw != requests {
		t.Errorf("raw_connections_total = %v, want %d", raw, requests)
	}

	total := metricValue(t, conn.ConnectionsTotal.WithLabelValues(
		"HTTP", "TCP", listenAddr, "metrics.example.com", backendLabel))
	if total != requests {
		t.Errorf("connections_total = %v, want %d", total, requests)
	}

	// Every connection is closed by the client, so the gauge must unwind.
	open := conn.OpenConnections.WithLabelValues(
		"HTTP", "TCP", listenAddr, "metrics.example.com", backendLabel)
	eventually(t, "open_connections to return to zero", func() bool {
		return metricValue(t, open) == 0
	})
}

// TestMetricsCountUnroutedConnections checks that a connection we decline to
// route still counts as raw, but never as a routed connection.
func TestMetricsCountUnroutedConnections(t *testing.T) {
	backend := testenv.StartHTTPBackend(t, "only", false)

	env := testenv.Start(t, testenv.Host{Match: "known.example.com", HTTP: backend.Ref()})
	listenAddr := env.Addr(config.PROTO_HTTP)

	mustFail(t, httpClientVia(listenAddr), "http://unknown.example.com/p")

	eventually(t, "raw_connections_total to reach 1", func() bool {
		return metricValue(t, conn.RawConnectionsTotal.WithLabelValues("HTTP", "TCP", listenAddr)) == 1
	})
}

// TestMetricsCountBackendFailures points a host at a port nothing is listening
// on, which must be recorded as a connection error rather than a connection.
func TestMetricsCountBackendFailures(t *testing.T) {
	deadHost, deadPort := reserveClosedPort(t)

	env := testenv.Start(t, testenv.Host{
		Match: "dead.example.com",
		HTTP:  &testenv.BackendRef{Host: deadHost, Port: deadPort},
	})
	listenAddr := env.Addr(config.PROTO_HTTP)

	mustFail(t, httpClientVia(listenAddr), "http://dead.example.com/p")

	backendLabel := net.JoinHostPort(deadHost, itoa(deadPort))
	eventually(t, "connection_errors_total to reach 1", func() bool {
		return metricValue(t, conn.ConnectionErrorsTotal.WithLabelValues(
			"HTTP", "TCP", listenAddr, "dead.example.com", backendLabel)) == 1
	})

	total := metricValue(t, conn.ConnectionsTotal.WithLabelValues(
		"HTTP", "TCP", listenAddr, "dead.example.com", backendLabel))
	if total != 0 {
		t.Errorf("connections_total = %v, want 0 for a backend that never connected", total)
	}
}

// reserveClosedPort returns an address that is guaranteed not to be listening.
func reserveClosedPort(t *testing.T) (string, int) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	host, port := addrParts(t, ln.Addr().String())
	if err := ln.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return host, port
}
