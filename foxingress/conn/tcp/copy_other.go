//go:build !linux

package tcp

import "net"

func copyConn(dst net.Conn, src net.Conn) ([]byte, error) {
	return copyBuffered(dst, src)
}
