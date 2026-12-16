package testenv

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"testing"
)

// UDPBackend is a datagram origin server. It echoes every payload datagram
// back to its sender, prefixed with its own name so tests can tell which
// backend answered.
type UDPBackend struct {
	recorder

	host string
	port int
	name string

	// proxyProtocol flows deliver the PROXY header as its own leading
	// datagram, so the first datagram of each flow is consumed as a header
	// rather than echoed.
	proxyProtocol bool

	mu   sync.Mutex
	seen map[string]bool
}

// Ref points a config entry at this backend.
func (b *UDPBackend) Ref() *BackendRef {
	return &BackendRef{Host: b.host, Port: b.port}
}

// Addr is the backend's listening address.
func (b *UDPBackend) Addr() string {
	return net.JoinHostPort(b.host, strconv.Itoa(b.port))
}

// StartUDPBackend starts a datagram origin on an ephemeral loopback port.
func StartUDPBackend(t *testing.T, name string, proxyProtocol bool) *UDPBackend {
	t.Helper()

	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen for UDP test backend: %v", err)
	}
	t.Cleanup(func() {
		_ = pc.Close()
	})

	b := &UDPBackend{
		name:          name,
		proxyProtocol: proxyProtocol,
		seen:          make(map[string]bool),
	}
	b.host, b.port = splitHostPort(t, pc.LocalAddr())

	go b.serve(pc)

	return b
}

func (b *UDPBackend) serve(pc *net.UDPConn) {
	buf := make([]byte, 65535)
	for {
		n, addr, err := pc.ReadFromUDP(buf)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				b.addErr(fmt.Errorf("backend read: %w", err))
			}
			return
		}

		pkt := make([]byte, n)
		copy(pkt, buf[:n])

		if b.firstDatagram(addr) && b.proxyProtocol {
			hdr, err := ParseProxyHeader(bytes.NewReader(pkt))
			if err != nil {
				b.addErr(fmt.Errorf("backend: %w", err))
				continue
			}
			b.addProxy(hdr)
			continue
		}

		reply := append([]byte(b.name+"|"), pkt...)
		if _, err := pc.WriteToUDP(reply, addr); err != nil {
			b.addErr(fmt.Errorf("backend write: %w", err))
			return
		}
	}
}

// firstDatagram reports whether this is the first datagram seen from addr.
func (b *UDPBackend) firstDatagram(addr *net.UDPAddr) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	key := addr.String()
	if b.seen[key] {
		return false
	}
	b.seen[key] = true
	return true
}
