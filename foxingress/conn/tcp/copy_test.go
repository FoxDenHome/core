package tcp

import (
	"bytes"
	"crypto/rand"
	"io"
	"net"
	"sync"
	"testing"
)

// tcpPair returns both ends of a loopback TCP connection.
func tcpPair(t *testing.T) (*net.TCPConn, *net.TCPConn) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() {
		_ = ln.Close()
	}()

	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()

	dialed, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	other := <-accepted
	if other == nil {
		t.Fatal("accept failed")
	}

	t.Cleanup(func() {
		_ = dialed.Close()
		_ = other.Close()
	})
	return dialed.(*net.TCPConn), other.(*net.TCPConn)
}

// copyThrough sends payload into one pair, copies it across to a second pair
// with copyConn and returns what arrives on the far end.
func copyThrough(t *testing.T, payload []byte) []byte {
	t.Helper()

	srcWriter, src := tcpPair(t)
	dst, dstReader := tcpPair(t)

	go func() {
		_, _ = srcWriter.Write(payload)
		_ = srcWriter.CloseWrite()
	}()

	copyDone := make(chan error, 1)
	go func() {
		written, err := copyConn(dst, src)
		if err == nil && written != int64(len(payload)) {
			err = io.ErrShortWrite
		}
		_ = dst.CloseWrite()
		copyDone <- err
	}()

	got, err := io.ReadAll(dstReader)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := <-copyDone; err != nil {
		t.Fatalf("copyConn: %v", err)
	}
	return got
}

func TestCopyConn(t *testing.T) {
	for _, size := range []int{0, 1, spliceChunk - 1, spliceChunk, spliceChunk + 1, 8 << 20} {
		payload := make([]byte, size)
		_, _ = rand.Read(payload)

		if got := copyThrough(t, payload); !bytes.Equal(got, payload) {
			t.Errorf("size %d: received %d bytes that do not match the payload", size, len(got))
		}
	}
}

// TestCopyConnConcurrent runs more copies at once than the per-user pipe
// budget allowed with 1 MiB pipes.
func TestCopyConnConcurrent(t *testing.T) {
	payload := make([]byte, 1<<20)
	_, _ = rand.Read(payload)

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := copyThrough(t, payload); !bytes.Equal(got, payload) {
				t.Errorf("received %d bytes that do not match the payload", len(got))
			}
		}()
	}
	wg.Wait()
}
