//go:build linux

package tcp

import (
	"net"
	"syscall"
	"testing"

	"github.com/FoxDenHome/core/foxingress/config"
)

func TestListenerDefersAccept(t *testing.T) {
	l := startListener(t, config.PROTO_HTTPS, clientHeaderTimeout)

	raw, err := l.listener.(*net.TCPListener).SyscallConn()
	if err != nil {
		t.Fatalf("syscall conn: %v", err)
	}

	var value int
	var sockErr error
	err = raw.Control(func(fd uintptr) {
		value, sockErr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_DEFER_ACCEPT)
	})
	if err != nil || sockErr != nil {
		t.Fatalf("getsockopt: %v / %v", err, sockErr)
	}
	if value == 0 {
		t.Error("TCP_DEFER_ACCEPT is not enabled on the listener")
	}
}
