package tcp

import (
	"io"
	"net"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
)

func startListener(t *testing.T, proto config.BackendProtocol, headerTimeout time.Duration) *Listener {
	t.Helper()

	l, err := NewListener("127.0.0.1:0", proto, nil)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		_ = l.Close()
	})
	l.headerTimeout = headerTimeout
	go l.Start()
	return l
}

// TestStalledClientIsDropped sends a partial ClientHello and then nothing,
// which must not hold the connection open past the header timeout.
func TestStalledClientIsDropped(t *testing.T) {
	for _, proto := range []config.BackendProtocol{config.PROTO_HTTP, config.PROTO_HTTPS} {
		l := startListener(t, proto, 200*time.Millisecond)

		client, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer func() {
			_ = client.Close()
		}()

		if _, err := client.Write([]byte{0x16}); err != nil {
			t.Fatalf("write: %v", err)
		}

		_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
		start := time.Now()
		if _, err := client.Read(make([]byte, 1)); err != io.EOF {
			t.Errorf("%s: read returned %v, want io.EOF from the proxy closing the connection", proto.String(), err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("%s: proxy took %v to drop a stalled client", proto.String(), elapsed)
		}
	}
}
