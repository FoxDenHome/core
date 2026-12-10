//go:build !linux

package ntp

import (
	"context"
	"net"
)

func KernelSynced() bool { return true }

func Listen(ctx context.Context, addr string) (net.PacketConn, error) {
	var lc net.ListenConfig
	return lc.ListenPacket(ctx, "udp", addr)
}
