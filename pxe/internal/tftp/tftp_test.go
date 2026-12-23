package tftp

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FoxDenHome/core/pxe/internal/store"
)

func serve(t *testing.T, files map[string][]byte) *net.UDPAddr {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Open: store.Dir(dir).Open, Timeout: 50 * time.Millisecond}
	go func() { _ = s.Serve(t.Context(), conn) }()
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		t.Fatal("not a UDP address")
	}
	return addr
}

type client struct {
	t      *testing.T
	conn   *net.UDPConn
	server *net.UDPAddr
}

func send(t *testing.T, server *net.UDPAddr, op uint16, fields ...string) *client {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	packet := binary.BigEndian.AppendUint16(nil, op)
	packet = append(packet, strings.Join(fields, "\x00")+"\x00"...)
	if _, err := conn.WriteToUDP(packet, server); err != nil {
		t.Fatal(err)
	}
	return &client{t: t, conn: conn}
}

func (c *client) read() (op, block uint16, rest []byte) {
	c.t.Helper()
	buf := make([]byte, 65536)
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, from, err := c.conn.ReadFromUDP(buf)
	if err != nil {
		c.t.Fatal(err)
	}
	c.server = from
	op = binary.BigEndian.Uint16(buf)
	if op == opOACK {
		return op, 0, buf[2:n]
	}
	return op, binary.BigEndian.Uint16(buf[2:]), buf[4:n]
}

func (c *client) ack(block uint16) {
	c.t.Helper()
	b := binary.BigEndian.AppendUint16(nil, opACK)
	if _, err := c.conn.WriteToUDP(binary.BigEndian.AppendUint16(b, block), c.server); err != nil {
		c.t.Fatal(err)
	}
}

// download receives a file, ignoring a share of the packets
func (c *client) download(block, window int, loss float64) []byte {
	c.t.Helper()
	var out []byte
	next := uint16(1)
	pending := 0
	for {
		op, number, data := c.read()
		if op != opDATA {
			c.t.Fatalf("op %d: %q", op, data)
		}
		if rand.Float64() < loss {
			continue
		}
		if number != next {
			c.ack(next - 1)
			pending = 0
			continue
		}
		out = append(out, data...)
		next++
		pending++
		if len(data) < block {
			c.ack(number)
			return out
		}
		if pending == window {
			c.ack(number)
			pending = 0
		}
	}
}

func random(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(rand.Uint32())
	}
	return b
}

func TestPlain(t *testing.T) {
	// 1024 is a multiple of the block size: ends in an empty block
	for _, size := range []int{0, 1, 512, 1024, 5000} {
		data := random(size)
		c := send(t, serve(t, map[string][]byte{"f": data}), opRRQ, "f", "octet")
		if got := c.download(512, 1, 0); !bytes.Equal(got, data) {
			t.Errorf("%d bytes: got %d", size, len(got))
		}
	}
}

func TestOptions(t *testing.T) {
	data := random(100_000)
	c := send(t, serve(t, map[string][]byte{"f": data}), opRRQ,
		"/f", "octet", "tsize", "0", "BLKSIZE", "9000", "windowsize", "4", "unknown", "1")
	op, _, oack := c.read()
	want := "blksize\x001468\x00windowsize\x004\x00tsize\x00100000\x00"
	if op != opOACK || string(oack) != want {
		t.Fatalf("op %d: %q", op, oack)
	}
	c.ack(0)
	if got := c.download(1468, 4, 0); !bytes.Equal(got, data) {
		t.Errorf("got %d bytes", len(got))
	}
}

func TestLoss(t *testing.T) {
	data := random(60_000)
	c := send(t, serve(t, map[string][]byte{"f": data}), opRRQ, "f", "octet", "windowsize", "4")
	c.read()
	c.ack(0)
	if got := c.download(512, 4, 0.03); !bytes.Equal(got, data) {
		t.Errorf("got %d bytes", len(got))
	}
}

func TestBlockNumbersWrap(t *testing.T) {
	data := random(8 * 70_000)
	c := send(t, serve(t, map[string][]byte{"f": data}), opRRQ, "f", "octet", "blksize", "8", "windowsize", "16")
	c.read()
	c.ack(0)
	if got := c.download(8, 16, 0); !bytes.Equal(got, data) {
		t.Errorf("got %d bytes", len(got))
	}
}

func TestRefuses(t *testing.T) {
	server := serve(t, map[string][]byte{"f": nil, ".hidden": nil})
	for _, tc := range []struct {
		op   uint16
		name string
		code uint16
	}{
		{opRRQ, "missing", errNotFound},
		{opRRQ, "../f", errNotFound},
		{opRRQ, "/etc/passwd", errNotFound},
		{opRRQ, ".hidden", errNotFound},
		{opRRQ, "", errNotFound},
		{opWRQ, "f", errAccess},
	} {
		t.Run(fmt.Sprintf("%d %s", tc.op, tc.name), func(t *testing.T) {
			op, code, _ := send(t, server, tc.op, tc.name, "octet").read()
			if op != opERROR || code != tc.code {
				t.Errorf("op %d, code %d", op, code)
			}
		})
	}
}

func TestServeStops(t *testing.T) {
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- (&Server{}).Serve(ctx, conn) }()
	cancel()
	if err := <-done; err != context.Canceled {
		t.Error(err)
	}
}
