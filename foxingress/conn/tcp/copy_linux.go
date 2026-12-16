//go:build linux

package tcp

import (
	"io"
	"net"
	"os"
	"syscall"
)

const (
	spliceFMove     = 0x1
	spliceFNonblock = 0x2

	// spliceChunk matches the default pipe capacity (16 pages), so a pump
	// never asks for more than the pipe can hold.
	spliceChunk = 64 * 1024
)

// copyConn copies src to dst until EOF, like io.Copy.
//
// Between two TCP connections it splices through a pipe of the default size.
// io.Copy would also splice, but Go grows its pipes to 1 MiB, which is charged
// against the per-user fs.pipe-user-pages-soft budget (64 MiB by default).
// Every proxied connection holds two pipes, so after a few dozen connections
// the budget runs out and the kernel silently hands out 1-2 page pipes,
// multiplying the syscalls needed per byte. Default-sized pipes stretch the
// same budget to hundreds of connections.
func copyConn(dst net.Conn, src net.Conn) (int64, error) {
	dstTCP, dstOk := dst.(*net.TCPConn)
	srcTCP, srcOk := src.(*net.TCPConn)
	if dstOk && srcOk {
		written, handled, err := spliceConn(dstTCP, srcTCP)
		if handled {
			return written, err
		}
	}
	return io.Copy(dst, src)
}

// spliceConn reports handled == false if it did no work and the caller should
// fall back to a regular copy.
func spliceConn(dst *net.TCPConn, src *net.TCPConn) (written int64, handled bool, err error) {
	srcRaw, err := src.SyscallConn()
	if err != nil {
		return 0, false, nil
	}
	dstRaw, err := dst.SyscallConn()
	if err != nil {
		return 0, false, nil
	}

	var pipe [2]int
	if err := syscall.Pipe2(pipe[:], syscall.O_CLOEXEC|syscall.O_NONBLOCK); err != nil {
		return 0, false, nil
	}
	defer func() {
		_ = syscall.Close(pipe[0])
		_ = syscall.Close(pipe[1])
	}()

	for {
		// Socket -> pipe. The pipe is always empty here, so EAGAIN can only
		// mean the socket has no data yet and we should wait for it.
		var inPipe int64
		var spliceErr error
		err = srcRaw.Read(func(fd uintptr) bool {
			inPipe, spliceErr = spliceRetry(int(fd), pipe[1], spliceChunk)
			return spliceErr != syscall.EAGAIN
		})
		if err != nil {
			return written, true, err
		}
		if spliceErr != nil {
			if written == 0 && spliceErr == syscall.EINVAL {
				// The socket does not support splice (e.g. MPTCP on older kernels)
				return 0, false, nil
			}
			return written, true, os.NewSyscallError("splice", spliceErr)
		}
		if inPipe == 0 {
			return written, true, nil
		}

		// Pipe -> socket. EAGAIN means the socket's send buffer is full.
		for inPipe > 0 {
			var moved int64
			err = dstRaw.Write(func(fd uintptr) bool {
				moved, spliceErr = spliceRetry(pipe[0], int(fd), int(inPipe))
				return spliceErr != syscall.EAGAIN
			})
			if err != nil {
				return written, true, err
			}
			if spliceErr != nil {
				return written, true, os.NewSyscallError("splice", spliceErr)
			}
			if moved == 0 {
				return written, true, io.ErrShortWrite
			}
			inPipe -= moved
			written += moved
		}
	}
}

func spliceRetry(rfd int, wfd int, n int) (int64, error) {
	for {
		moved, err := syscall.Splice(rfd, nil, wfd, nil, n, spliceFMove|spliceFNonblock)
		if err != syscall.EINTR {
			return moved, err
		}
	}
}
