package ntp

import (
	"context"
	"net"
	"strings"
	"syscall"
)

const (
	staUnsync = 0x40 // STA_UNSYNC
	timeError = 5    // TIME_ERROR, what adjtimex returns while unsynchronized
	// IPV6_FREEBIND, which package syscall doesn't have
	ipv6Freebind = 78
)

// KernelSynced is whether the kernel's clock is synchronized, as whoever
// disciplines it (systemd-timesyncd) last told it. Reading needs no privileges.
func KernelSynced() bool {
	var tx syscall.Timex
	state, err := syscall.Adjtimex(&tx)
	return err == nil && state != timeError && tx.Status&staUnsync == 0
}

// Listen binds addr even while it isn't on any interface yet (IP_FREEBIND),
// so the server can start before UniFi has brought its bridges up.
func Listen(ctx context.Context, addr string) (net.PacketConn, error) {
	lc := net.ListenConfig{
		Control: func(network, _ string, c syscall.RawConn) error {
			var serr error
			err := c.Control(func(fd uintptr) {
				if strings.HasSuffix(network, "6") {
					serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, ipv6Freebind, 1)
				} else {
					serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_FREEBIND, 1)
				}
			})
			if err != nil {
				return err
			}
			return serr
		},
	}
	return lc.ListenPacket(ctx, "udp", addr)
}
