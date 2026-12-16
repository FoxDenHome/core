//go:build linux

package tcp

import (
	"log"
	"syscall"
	"time"
)

// listenControl enables TCP_DEFER_ACCEPT, so the kernel only hands us a
// connection once the client has sent data. HTTP and TLS clients always speak
// first, so connections that never do (scanners, half-open) never cost a
// goroutine. Failing to set it is not fatal.
func listenControl(network string, address string, c syscall.RawConn) error {
	timeout := max(int(clientHeaderTimeout/time.Second), 1)

	var sockErr error
	err := c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_DEFER_ACCEPT, timeout)
	})
	if err == nil {
		err = sockErr
	}
	if err != nil {
		log.Printf("Could not enable TCP_DEFER_ACCEPT on %s: %v", address, err)
	}
	return nil
}
