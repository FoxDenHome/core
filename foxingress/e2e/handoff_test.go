package e2e

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/internal/testenv"
)

const upgradeRequest = "GET /ws HTTP/1.1\r\nHost: ws.example.com\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n"

// startUpgradeBackend starts an origin that, like a websocket server, turns
// the connection into a bidirectional stream. It echoes everything, then
// "bye" once the client half-closes.
func startUpgradeBackend(t *testing.T) *testenv.BackendRef {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		_ = ln.Close()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() {
					_ = c.Close()
				}()
				rd := bufio.NewReader(c)
				if _, err := http.ReadRequest(rd); err != nil {
					return
				}
				_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
				if _, err := io.Copy(c, rd); err != nil {
					return
				}
				// Leaves time for a restart while half-closed
				time.Sleep(200 * time.Millisecond)
				_, _ = io.WriteString(c, "bye")
			}()
		}
	}()

	host, port := addrParts(t, ln.Addr().String())
	return &testenv.BackendRef{Host: host, Port: port}
}

type stream struct {
	t *testing.T
	*net.TCPConn
	rd *bufio.Reader
}

func dialStream(t *testing.T, addr string) *stream {
	t.Helper()

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Close()
	})
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	return &stream{t: t, TCPConn: c.(*net.TCPConn), rd: bufio.NewReader(c)}
}

func (s *stream) send(data string) {
	s.t.Helper()

	if _, err := io.WriteString(s, data); err != nil {
		s.t.Fatalf("send: %v", err)
	}
}

func (s *stream) expectUpgrade() {
	s.t.Helper()

	resp, err := http.ReadResponse(s.rd, nil)
	if err != nil {
		s.t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		s.t.Fatalf("status %d", resp.StatusCode)
	}
}

func (s *stream) expect(want string) {
	s.t.Helper()

	got := make([]byte, len(want))
	if _, err := io.ReadFull(s.rd, got); err != nil {
		s.t.Fatalf("read: %v", err)
	}
	if string(got) != want {
		s.t.Fatalf("received %q, want %q", got, want)
	}
}

func (s *stream) expectEOF() {
	s.t.Helper()

	if _, err := s.rd.ReadByte(); err != io.EOF {
		s.t.Fatalf("read returned %v, want EOF", err)
	}
}

func TestHandoffKeepsStream(t *testing.T) {
	env := testenv.Start(t, testenv.Host{Match: "ws.example.com", HTTP: startUpgradeBackend(t)})
	c := dialStream(t, env.Addr(config.PROTO_HTTP))
	c.send(upgradeRequest)
	c.expectUpgrade()

	for range 3 {
		env.Restart()
		c.send("ping")
		c.expect("ping")
	}

	// Half-closed: only the backend's direction is left
	if err := c.CloseWrite(); err != nil {
		t.Fatalf("half-close: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	env.Restart()
	c.expect("bye")
	c.expectEOF()
}

// TestHandoffDuringNegotiation restarts in the middle of a request's header.
func TestHandoffDuringNegotiation(t *testing.T) {
	env := testenv.Start(t, testenv.Host{Match: "ws.example.com", HTTP: startUpgradeBackend(t)})
	c := dialStream(t, env.Addr(config.PROTO_HTTP))

	const parts = 4
	for i := range parts {
		c.send(upgradeRequest[i*len(upgradeRequest)/parts : (i+1)*len(upgradeRequest)/parts])
		if i < parts-1 {
			time.Sleep(20 * time.Millisecond)
			env.Restart()
		}
	}
	c.expectUpgrade()
	c.send("ping")
	c.expect("ping")
}

// TestHandoffUnderLoad restarts while all buffers on the way are full, so there
// is data in foxIngress's own pipes, none of which may be lost or repeated.
func TestHandoffUnderLoad(t *testing.T) {
	env := testenv.Start(t, testenv.Host{Match: "ws.example.com", HTTP: startUpgradeBackend(t)})
	c := dialStream(t, env.Addr(config.PROTO_HTTP))
	c.send(upgradeRequest)
	c.expectUpgrade()

	payload := make([]byte, 64<<20)
	_, _ = rand.Read(payload)
	go func() {
		_, _ = c.Write(payload)
		_ = c.CloseWrite()
	}()

	const restarts = 16
	got := make([]byte, len(payload))
	for i := range restarts {
		// Time to fill up while nothing is read, on every other round
		if i%2 == 0 {
			time.Sleep(50 * time.Millisecond)
		}
		env.Restart()
		chunk := got[i*len(got)/restarts : (i+1)*len(got)/restarts]
		if _, err := io.ReadFull(c.rd, chunk); err != nil {
			t.Fatalf("read after restart %d: %v", i, err)
		}
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("received data does not match what was sent")
	}
	c.expect("bye")
	c.expectEOF()
}

func TestHandoffKeepsUDPFlows(t *testing.T) {
	useTestSniffer(t)

	backend := testenv.StartUDPBackend(t, "udp", true)
	ref := backend.Ref()
	ref.ProxyProtocol = true
	env := testenv.Start(t, testenv.Host{Match: "udp.example.com", QUIC: ref})

	routed := dialUDP(t, env.Addr(config.PROTO_QUIC))
	routed.send("udp.example.com\nhello")
	if got, want := routed.recv(), "udp|udp.example.com\nhello"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	unrouted := dialUDP(t, env.Addr(config.PROTO_QUIC))
	unrouted.send("no hostname")

	for range 3 {
		env.Restart()
		// Only a flow that is still known gets anywhere without a hostname
		routed.send("more")
		if got, want := routed.recv(), "udp|more"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}

	unrouted.send("udp.example.com\nlate")
	if got, want := unrouted.recv(), "udp|udp.example.com\nlate"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// A new backend connection would have started with another PROXY header
	if n := len(backend.ProxyHeaders()); n != 2 {
		t.Errorf("backend saw %d flows, want 2", n)
	}
}
