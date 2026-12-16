//go:build !linux

package tcp

import (
	"io"
	"net"
)

func copyConn(dst net.Conn, src net.Conn) (int64, error) {
	return io.Copy(dst, src)
}
