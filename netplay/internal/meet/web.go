package meet

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/FoxDenHome/core/netplay/internal/ws"
)

const (
	webIdle    = 60 * time.Second // without a word, and the connection is closed: a game says something far more often
	webWaiting = 512              // datagrams for one that is slow; more are lost, as on any network
)

var webCount atomic.Uint64

// A webPeer is a browser's connection, in which every message is a datagram.
type webPeer struct {
	number uint64
	from   string
	out    chan []byte
}

// send never waits. The datagram is copied, as it is written later
func (p *webPeer) send(datagram []byte) {
	select {
	case p.out <- append([]byte(nil), datagram...):
	default:
	}
}

func (p *webPeer) key() string             { return "web " + strconv.FormatUint(p.number, 10) }
func (p *webPeer) host() string            { return p.from }
func (p *webPeer) address() netip.AddrPort { return netip.AddrPort{} }

// clientHost is the address that a connection counts for: what the proxy on this machine says, else its own.
func clientHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	address, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	if address.Unmap().IsLoopback() {
		if real, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); err == nil {
			address = real
		}
	}
	return hostOf(address.Unmap())
}

// ServeHTTP takes a WebSocket of any page: what a game's code is for, a page's address can't do.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := &webPeer{number: webCount.Add(1), from: clientHost(r), out: make(chan []byte, webWaiting)}
	if !s.reserve(p.from) {
		http.Error(w, "too many connections", http.StatusServiceUnavailable)
		return
	}
	defer s.release(p.from)
	conn, err := ws.Upgrade(w, r, largestDatagram)
	if err != nil {
		return
	}
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		ping := time.NewTicker(webIdle / 3)
		defer ping.Stop()
		for {
			var err error
			select {
			case <-done:
				return
			case datagram := <-p.out:
				err = conn.WriteBinary(datagram)
			case <-ping.C:
				err = conn.Ping()
			}
			if err != nil {
				conn.Close() // the reader finds out
				return
			}
		}
	}()
	for {
		_ = conn.SetReadDeadline(time.Now().Add(webIdle))
		op, data, err := conn.Read()
		if err != nil {
			return
		}
		if op == ws.OpBinary {
			s.hear(p, data)
		}
	}
}

func (s *Server) reserve(host string) bool {
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.connections >= s.limits.connections || s.connectionsOf[host] >= s.limits.ofAddress {
		return false
	}
	s.connections++
	s.connectionsOf[host]++
	return true
}

func (s *Server) release(host string) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.connections--
	s.less(s.connectionsOf, host)
}
