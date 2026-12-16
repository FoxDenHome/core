//go:build linux

package tcp

import (
	"errors"
	"net"
	"testing"
	"time"
)

func TestSpliceConnHandlesTCP(t *testing.T) {
	srcWriter, src := tcpPair(t)
	dst, _ := tcpPair(t)

	_ = srcWriter.Close()
	written, handled, err := spliceConn(dst, src)
	if !handled || err != nil || written != 0 {
		t.Errorf("spliceConn = (%d, %v, %v), want (0, true, nil)", written, handled, err)
	}
}

func TestSpliceConnReturnsErrClosed(t *testing.T) {
	_, src := tcpPair(t)
	dst, _ := tcpPair(t)

	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = src.Close()
	}()

	_, handled, err := spliceConn(dst, src)
	if !handled || !errors.Is(err, net.ErrClosed) {
		t.Errorf("spliceConn = (%v, %v), want (true, net.ErrClosed)", handled, err)
	}
}
