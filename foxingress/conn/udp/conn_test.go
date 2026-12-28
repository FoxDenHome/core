package udp

import (
	"net"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
	"github.com/FoxDenHome/core/foxingress/internal/handoff"
)

// TestBackendWriteErrorClosesFlow checks that a flow whose backend can't be
// written to is closed. Left open, its queue fills up, and then the listener
// blocks on it, along with every other flow.
func TestBackendWriteErrorClosesFlow(t *testing.T) {
	backend, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = backend.Close()
	}()
	beConn, err := net.Dial("udp", backend.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	socket, err := handoff.NewSocket(beConn)
	_ = beConn.Close()
	if err != nil {
		t.Skipf("can't make a flow: %v", err)
	}

	l, err := NewListener("127.0.0.1:0", config.PROTO_QUIC, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = l.Close()
	}()
	client, err := net.Dial("udp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = client.Close()
	}()

	l.inheritFlow(&handoff.UDPFlow{
		Client:   client.LocalAddr().(*net.UDPAddr).AddrPort(),
		Backend:  &handoff.Backend{Socket: socket},
		Answered: true,
	})
	flow := l.conns[makeConnKey(client.LocalAddr().(*net.UDPAddr))]
	if flow == nil {
		t.Fatal("no flow")
	}
	// Makes every write fail, but no read
	_ = flow.beConn.SetWriteDeadline(conn.Interrupted)
	go l.Start()

	if _, err := client.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-flow.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the flow is still open after its backend write failed")
	}
}
