package stun

import (
	"bytes"
	"encoding/binary"
	"net"
	"net/netip"
	"testing"
	"time"
)

func request(tid byte) []byte {
	req := make([]byte, 20)
	binary.BigEndian.PutUint16(req[0:2], bindingRequest)
	binary.BigEndian.PutUint32(req[4:8], magicCookie)
	for i := 8; i < 20; i++ {
		req[i] = tid + byte(i)
	}
	return req
}

// xorMapped decodes the response's XOR-MAPPED-ADDRESS.
func xorMapped(t *testing.T, req, resp []byte) netip.AddrPort {
	t.Helper()
	if binary.BigEndian.Uint16(resp[0:2]) != bindingResponse || !bytes.Equal(resp[4:20], req[4:20]) {
		t.Fatalf("not a response to the request: %x", resp)
	}
	if int(binary.BigEndian.Uint16(resp[2:4])) != len(resp)-20 {
		t.Fatalf("length %d, have %d", binary.BigEndian.Uint16(resp[2:4]), len(resp)-20)
	}
	for b := resp[20:]; len(b) >= 4; {
		typ, n := binary.BigEndian.Uint16(b[0:2]), int(binary.BigEndian.Uint16(b[2:4]))
		v := b[4 : 4+n]
		if typ == attrXorMapped {
			port := binary.BigEndian.Uint16(v[2:4]) ^ uint16(magicCookie>>16)
			ip := make([]byte, n-4)
			for i := range ip {
				ip[i] = v[4+i] ^ resp[4+i]
			}
			addr, _ := netip.AddrFromSlice(ip)
			return netip.AddrPortFrom(addr, port)
		}
		b = b[4+(n+3)/4*4:]
	}
	t.Fatalf("no XOR-MAPPED-ADDRESS in %x", resp)
	return netip.AddrPort{}
}

func TestAnswer(t *testing.T) {
	for _, from := range []string{"203.0.113.7:54321", "[2001:db8::1234]:3478", "[::ffff:198.51.100.2]:1"} {
		addr := netip.MustParseAddrPort(from)
		req := request(1)
		got := xorMapped(t, req, Answer(req, addr))
		want := netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
		if got != want {
			t.Errorf("%s: mapped %s, want %s", from, got, want)
		}
	}
}

func TestIgnores(t *testing.T) {
	from := netip.MustParseAddrPort("192.0.2.1:9")
	bad := request(0)
	bad[1] = 0x11 // not a binding request
	short := request(0)[:19]
	noCookie := request(0)
	noCookie[4] = 0
	badLen := append(request(0), 0, 0, 0, 0)
	for name, req := range map[string][]byte{"type": bad, "short": short, "cookie": noCookie, "length": badLen} {
		if Answer(req, from) != nil {
			t.Errorf("%s: answered", name)
		}
	}
}

func TestServe(t *testing.T) {
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Serve(conn) }()
	defer func() {
		conn.Close()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	}()

	c, err := net.DialUDP("udp", nil, conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	req := request(7)
	if _, err := c.Write(req); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1500)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := xorMapped(t, req, buf[:n]), c.LocalAddr().(*net.UDPAddr).AddrPort(); got != want {
		t.Errorf("mapped %s, want %s", got, want)
	}
}
