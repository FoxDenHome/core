package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn/udp"
	"github.com/FoxDenHome/core/foxingress/internal/testenv"
)

// sniffFirstLine stands in for the real QUIC Client Initial Packet parser. The
// point of these tests is foxIngress's own demultiplexing and forwarding, not
// clienthellod's packet parsing, so the hostname is simply the first line of
// the datagram.
func sniffFirstLine(pkt []byte) (string, error) {
	name, _, ok := bytes.Cut(pkt, []byte("\n"))
	if !ok || len(name) == 0 {
		return "", errors.New("no hostname line in datagram")
	}
	return string(name), nil
}

// useTestSniffer swaps in the line-based sniffer for the duration of the test.
// It must be called before the listener starts.
func useTestSniffer(t *testing.T) {
	t.Helper()

	previous := udp.RegisterSniffer(config.PROTO_QUIC, sniffFirstLine)
	t.Cleanup(func() {
		udp.RegisterSniffer(config.PROTO_QUIC, previous)
	})
}

// udpClient is a client socket pointed at the QUIC listener.
type udpClient struct {
	t    *testing.T
	conn *net.UDPConn
}

func dialUDP(t *testing.T, addr string) *udpClient {
	t.Helper()

	raddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		t.Fatalf("resolve %q: %v", addr, err)
	}
	c, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		t.Fatalf("dial %q: %v", addr, err)
	}
	t.Cleanup(func() {
		_ = c.Close()
	})
	return &udpClient{t: t, conn: c}
}

func (c *udpClient) send(payload string) {
	c.t.Helper()

	if _, err := c.conn.Write([]byte(payload)); err != nil {
		c.t.Fatalf("send %q: %v", payload, err)
	}
}

// recv waits for one datagram.
func (c *udpClient) recv() string {
	c.t.Helper()

	if err := c.conn.SetReadDeadline(time.Now().Add(requestTimeout)); err != nil {
		c.t.Fatalf("set read deadline: %v", err)
	}
	buf := make([]byte, 65535)
	n, err := c.conn.Read(buf)
	if err != nil {
		c.t.Fatalf("recv: %v", err)
	}
	return string(buf[:n])
}

// recvNothing asserts that no datagram arrives within a short grace period.
func (c *udpClient) recvNothing() {
	c.t.Helper()

	if err := c.conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
		c.t.Fatalf("set read deadline: %v", err)
	}
	buf := make([]byte, 65535)
	n, err := c.conn.Read(buf)
	if err == nil {
		c.t.Fatalf("unexpectedly received %q", buf[:n])
	}
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		c.t.Fatalf("expected a read timeout, got %v", err)
	}
}

func TestQUICRoutesBySniffedHost(t *testing.T) {
	useTestSniffer(t)

	alpha := testenv.StartUDPBackend(t, "alpha", false)
	beta := testenv.StartUDPBackend(t, "beta", false)

	env := testenv.Start(t,
		testenv.Host{Match: "alpha.example.com", QUIC: alpha.Ref()},
		testenv.Host{Match: "beta.example.com", QUIC: beta.Ref()},
	)
	listenAddr := env.Addr(config.PROTO_QUIC)

	toAlpha := dialUDP(t, listenAddr)
	toAlpha.send("alpha.example.com\nhello")
	if got, want := toAlpha.recv(), "alpha|alpha.example.com\nhello"; got != want {
		t.Errorf("alpha flow got %q, want %q", got, want)
	}

	toBeta := dialUDP(t, listenAddr)
	toBeta.send("beta.example.com\nhello")
	if got, want := toBeta.recv(), "beta|beta.example.com\nhello"; got != want {
		t.Errorf("beta flow got %q, want %q", got, want)
	}
}

// TestQUICSubsequentDatagrams checks that once a flow is routed, later
// datagrams are forwarded without being re-sniffed.
func TestQUICSubsequentDatagrams(t *testing.T) {
	useTestSniffer(t)

	backend := testenv.StartUDPBackend(t, "be", false)
	env := testenv.Start(t,
		testenv.Host{Match: "flow.example.com", QUIC: backend.Ref()},
	)

	client := dialUDP(t, env.Addr(config.PROTO_QUIC))
	client.send("flow.example.com\nfirst")
	if got, want := client.recv(), "be|flow.example.com\nfirst"; got != want {
		t.Fatalf("first datagram got %q, want %q", got, want)
	}

	// These carry no hostname line at all: they must still be forwarded,
	// because the flow is already bound to a backend.
	for i := range 5 {
		payload := fmt.Sprintf("payload-%d", i)
		client.send(payload)
		if got, want := client.recv(), "be|"+payload; got != want {
			t.Errorf("datagram %d got %q, want %q", i, got, want)
		}
	}
}

// TestQUICDatagramsArriveIntact sends a burst without waiting for replies,
// which is where a shared receive buffer would corrupt datagrams.
func TestQUICDatagramsArriveIntact(t *testing.T) {
	useTestSniffer(t)

	backend := testenv.StartUDPBackend(t, "be", false)
	env := testenv.Start(t,
		testenv.Host{Match: "burst.example.com", QUIC: backend.Ref()},
	)

	client := dialUDP(t, env.Addr(config.PROTO_QUIC))
	client.send("burst.example.com\nopen")
	if got, want := client.recv(), "be|burst.example.com\nopen"; got != want {
		t.Fatalf("opening datagram got %q, want %q", got, want)
	}

	const burst = 16
	want := make(map[string]bool, burst)
	for i := range burst {
		// Distinct lengths and contents, so a datagram overwritten by a
		// later one is detectable rather than silently identical.
		payload := fmt.Sprintf("%03d-%s", i, bytes.Repeat([]byte{byte('a' + i%26)}, 64+i*7))
		want["be|"+payload] = true
		client.send(payload)
	}

	for range burst {
		got := client.recv()
		if !want[got] {
			t.Fatalf("received unexpected or corrupted datagram %q", got)
		}
		delete(want, got)
	}
	if len(want) != 0 {
		t.Errorf("%d datagrams never arrived", len(want))
	}
}

func TestQUICUnknownHostIsDropped(t *testing.T) {
	useTestSniffer(t)

	backend := testenv.StartUDPBackend(t, "be", false)
	env := testenv.Start(t,
		testenv.Host{Match: "known.example.com", QUIC: backend.Ref()},
	)

	client := dialUDP(t, env.Addr(config.PROTO_QUIC))
	client.send("unknown.example.com\nhello")
	client.recvNothing()

	if headers := backend.ProxyHeaders(); len(headers) != 0 {
		t.Errorf("backend was reached for an unrouted host")
	}
}

// TestQUICUnsniffableDatagramLeavesFlowOpen checks that a datagram the sniffer
// cannot read does not kill the flow: the hostname may arrive in a later one.
func TestQUICUnsniffableDatagramLeavesFlowOpen(t *testing.T) {
	useTestSniffer(t)

	backend := testenv.StartUDPBackend(t, "be", false)
	env := testenv.Start(t,
		testenv.Host{Match: "later.example.com", QUIC: backend.Ref()},
	)

	client := dialUDP(t, env.Addr(config.PROTO_QUIC))
	client.send("no-newline-here")
	client.recvNothing()

	client.send("later.example.com\nnow-routable")
	if got, want := client.recv(), "be|later.example.com\nnow-routable"; got != want {
		t.Errorf("after a failed sniff, got %q, want %q", got, want)
	}
}

func TestQUICProxyProtocol(t *testing.T) {
	useTestSniffer(t)

	backend := testenv.StartUDPBackend(t, "pp", true)
	ref := backend.Ref()
	ref.ProxyProtocol = true

	env := testenv.Start(t,
		testenv.Host{Match: "pp.example.com", QUIC: ref},
	)
	listenAddr := env.Addr(config.PROTO_QUIC)

	client := dialUDP(t, listenAddr)
	client.send("pp.example.com\nhello")
	if got, want := client.recv(), "pp|pp.example.com\nhello"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	headers := backend.ProxyHeaders()
	if len(headers) != 1 {
		t.Fatalf("backend saw %d PROXY headers, want 1 (errors: %v)", len(headers), backend.Errors())
	}
	hdr := headers[0]

	if hdr.Transport != 0x02 {
		t.Errorf("PROXY transport = 0x%02x, want 0x02 (DGRAM)", hdr.Transport)
	}
	if got, want := hdr.Dest.String(), listenAddr; got != want {
		t.Errorf("PROXY destination = %s, want the listener address %s", got, want)
	}
	if got, want := hdr.Source.String(), client.conn.LocalAddr().String(); got != want {
		t.Errorf("PROXY source = %s, want the client address %s", got, want)
	}
}

// TestQUICIdleTimeoutRetiresFlow checks that a flow is torn down after the idle
// timeout, so that a later datagram from the same client is routed afresh.
func TestQUICIdleTimeoutRetiresFlow(t *testing.T) {
	useTestSniffer(t)

	previous := udp.IdleTimeout
	udp.IdleTimeout = 250 * time.Millisecond
	t.Cleanup(func() {
		udp.IdleTimeout = previous
	})

	backend := testenv.StartUDPBackend(t, "idle", true)
	ref := backend.Ref()
	ref.ProxyProtocol = true

	env := testenv.Start(t,
		testenv.Host{Match: "idle.example.com", QUIC: ref},
	)

	client := dialUDP(t, env.Addr(config.PROTO_QUIC))
	client.send("idle.example.com\nfirst")
	if got, want := client.recv(), "idle|idle.example.com\nfirst"; got != want {
		t.Fatalf("first flow got %q, want %q", got, want)
	}

	time.Sleep(3 * udp.IdleTimeout)

	// A fresh flow means a fresh backend socket, and so a second PROXY
	// header.
	client.send("idle.example.com\nsecond")
	if got, want := client.recv(), "idle|idle.example.com\nsecond"; got != want {
		t.Fatalf("second flow got %q, want %q", got, want)
	}

	if headers := backend.ProxyHeaders(); len(headers) != 2 {
		t.Errorf("backend saw %d PROXY headers, want 2 (one per flow)", len(headers))
	}
}
