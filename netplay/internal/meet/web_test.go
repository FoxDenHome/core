package meet

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FoxDenHome/core/netplay/internal/ws"
)

type receiver interface {
	write(datagram []byte)
	read() []byte
}

type webEnd struct {
	t *testing.T
	c *ws.Conn
}

func (e webEnd) write(d []byte) {
	if err := e.c.WriteBinary(d); err != nil {
		e.t.Fatal(err)
	}
}

func (e webEnd) read() []byte {
	_ = e.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, d, err := e.c.Read()
	if err != nil {
		e.t.Fatal(err)
	}
	return d
}

type udpEnd struct {
	t *testing.T
	c *net.UDPConn
}

func (e udpEnd) write(d []byte) {
	if _, err := e.c.Write(d); err != nil {
		e.t.Fatal(err)
	}
}

func (e udpEnd) read() []byte {
	_ = e.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	d := make([]byte, 2048)
	n, err := e.c.Read(d)
	if err != nil {
		e.t.Fatal(err)
	}
	return d[:n]
}

// wait gives the next datagram of this kind, without its header.
func wait(t *testing.T, e receiver, kind byte) *reader {
	t.Helper()
	for range 20 {
		if d := e.read(); d[3] == kind {
			return &reader{rest: d[headerSize:]}
		}
	}
	t.Fatalf("none of kind %d", kind)
	return nil
}

// A browser joins a game that a program hosts.
func TestBrowserAndProgram(t *testing.T) {
	s := newServer(Usual)
	socket, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	go func() { _ = s.ServeUDP(socket) }()
	web := httptest.NewServer(s)
	defer web.Close()

	c, err := net.DialUDP("udp", nil, socket.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	host := udpEnd{t, c}
	conn, err := ws.Dial("ws://"+strings.TrimPrefix(web.URL, "http://")+"/", "https://example.com", 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	guest := webEnd{t, conn}

	open := func(proof uint64) writer {
		w := begin(kindOpen)
		w.u64(proof)
		w.u64(7)
		w.u8(0)
		w.text("A game")
		w.text("v1")
		return w
	}
	host.write(open(0))
	host.write(open(wait(t, host, kindProve).u64()))
	opened := wait(t, host, kindOpened)
	opened.u64()
	code := opened.text(codeLength)
	ask := func(proof uint64) writer {
		w := begin(kindAsk)
		w.u64(proof)
		w.u64(5)
		w.text(code)
		return w
	}
	guest.write(ask(0))
	guest.write(ask(wait(t, guest, kindProve).u64()))
	if r := wait(t, guest, kindMeet); r.u64() != 5 || r.u8() != 1 {
		t.Fatal("the game isn't there")
	}
	if r := wait(t, host, kindMeet); r.u64() != 5 || r.u8() != 1 || r.text(64) != "" {
		t.Fatal("the host is told an address of a browser")
	}
	guest.write(throughOf(5, 1100))
	if r := wait(t, host, kindThrough); len(r.rest) != 1108 {
		t.Fatal("not all of it came to the host")
	}
	host.write(throughOf(5, 900))
	if r := wait(t, guest, kindThrough); len(r.rest) != 908 {
		t.Fatal("not all of it came to the guest")
	}
}

func TestConnectionsOfOneAddress(t *testing.T) {
	l := Usual
	l.ofAddress = 2
	s := newServer(l)
	web := httptest.NewServer(s)
	defer web.Close()
	address := "ws://" + strings.TrimPrefix(web.URL, "http://") + "/"
	for range l.ofAddress {
		c, err := ws.Dial(address, "", 4096)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	if c, err := ws.Dial(address, "", 4096); err == nil {
		c.Close()
		t.Fatal("one too many")
	}
}

func TestClientHost(t *testing.T) {
	for _, each := range []struct{ remote, header, want string }{
		{"127.0.0.1:5", "192.0.2.1", "192.0.2.1"},
		{"192.0.2.9:5", "192.0.2.1", "192.0.2.9"}, // not our proxy
		{"[::1]:5", "2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64"},
		{"127.0.0.1:5", "", "127.0.0.1"},
	} {
		r := &http.Request{RemoteAddr: each.remote, Header: http.Header{"X-Real-Ip": {each.header}}}
		if got := clientHost(r); got != each.want {
			t.Errorf("%s with %q counts for %s", each.remote, each.header, got)
		}
	}
}
