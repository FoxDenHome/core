package tcp

import (
	"errors"
	"io"
	"net"
)

// copyBuffered copies src to dst until EOF. Like copyConn, it returns what it
// read but couldn't write.
func copyBuffered(dst net.Conn, src net.Conn) ([]byte, error) {
	buf := make([]byte, 32*1024)
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			written, err := dst.Write(buf[:n])
			if err != nil {
				return buf[written:n], err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}
