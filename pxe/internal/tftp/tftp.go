// Package tftp is a read-only TFTP server (RFC 1350) with the options
// firmware uses: blksize (RFC 2348), timeout and tsize (RFC 2349) and
// windowsize (RFC 7440).
package tftp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	opRRQ   = 1
	opWRQ   = 2
	opDATA  = 3
	opACK   = 4
	opERROR = 5
	opOACK  = 6

	errUndefined = 0
	errNotFound  = 1
	errAccess    = 2

	defaultBlock = 512
	// Fits an Ethernet frame, so nothing gets fragmented
	maxBlock  = 1468
	maxWindow = 16
	// Times a window is sent before giving up on the client
	attempts = 6
	// Transfers at once; more are dropped, and the client asks again
	maxTransfers = 32
)

// Server answers read requests with what Open returns.
type Server struct {
	Open func(name string) (*os.File, fs.FileInfo, error)
	// How long to wait for an ACK, unless the client asks for another time
	Timeout time.Duration
}

type request struct {
	name    string
	options map[string]string
}

func parseRequest(b []byte) (request, error) {
	fields := bytes.Split(b, []byte{0})
	// Every field ends in a NUL, so the last one is empty
	if len(fields) < 3 || len(fields[len(fields)-1]) != 0 {
		return request{}, errors.New("malformed request")
	}
	fields = fields[:len(fields)-1]
	req := request{name: string(fields[0]), options: map[string]string{}}
	for i := 2; i+1 < len(fields); i += 2 {
		req.options[strings.ToLower(string(fields[i]))] = string(fields[i+1])
	}
	return req, nil
}

// transfer is what was negotiated for one file
type transfer struct {
	block   int
	window  int
	timeout time.Duration
	// The OACK's options, empty if the client sent none we know
	oack []byte
}

func negotiate(options map[string]string, size int64, timeout time.Duration) transfer {
	t := transfer{block: defaultBlock, window: 1, timeout: timeout}
	accept := func(name string, value int64) {
		t.oack = fmt.Appendf(t.oack, "%s\x00%d\x00", name, value)
	}
	number := func(name string, low, high int) (int, bool) {
		v, err := strconv.Atoi(options[name])
		return v, err == nil && v >= low && v <= high
	}
	if v, ok := number("blksize", 8, 65464); ok {
		t.block = min(v, maxBlock)
		accept("blksize", int64(t.block))
	}
	if v, ok := number("windowsize", 1, 65535); ok {
		t.window = min(v, maxWindow)
		accept("windowsize", int64(t.window))
	}
	if v, ok := number("timeout", 1, 255); ok {
		// Has to be echoed as is
		t.timeout = time.Duration(v) * time.Second
		accept("timeout", int64(v))
	}
	if _, ok := options["tsize"]; ok {
		accept("tsize", size)
	}
	return t
}

func errorPacket(code uint16, message string) []byte {
	b := binary.BigEndian.AppendUint16(nil, opERROR)
	b = binary.BigEndian.AppendUint16(b, code)
	return append(append(b, message...), 0)
}

// Serve answers requests on conn until ctx is done.
func (s *Server) Serve(ctx context.Context, conn *net.UDPConn) error {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	// Clients only take answers from the address they asked
	local := &net.UDPAddr{}
	if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		local.IP = addr.IP
	}
	slots := make(chan struct{}, maxTransfers)
	buf := make([]byte, 2048)
	for {
		n, client, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		packet := bytes.Clone(buf[:n])
		select {
		case slots <- struct{}{}:
		default:
			continue
		}
		go func() {
			defer func() { <-slots }()
			if err := s.handle(ctx, local, client, packet); err != nil {
				log.Printf("tftp %s: %v", client, err)
			}
		}()
	}
}

func (s *Server) handle(ctx context.Context, local, client *net.UDPAddr, packet []byte) error {
	if len(packet) < 2 {
		return nil
	}
	op := binary.BigEndian.Uint16(packet)
	if op != opRRQ && op != opWRQ {
		return nil
	}
	// A port of its own per transfer, as the protocol wants. Connected, so
	// packets from anyone else don't get here.
	conn, err := net.DialUDP("udp", local, client)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()

	if op == opWRQ {
		_, err = conn.Write(errorPacket(errAccess, "read only"))
		return err
	}
	req, err := parseRequest(packet[2:])
	if err != nil {
		_, _ = conn.Write(errorPacket(errUndefined, err.Error()))
		return err
	}
	f, info, err := s.Open(req.name)
	if err != nil {
		_, _ = conn.Write(errorPacket(errNotFound, "file not found"))
		return fmt.Errorf("%q: %w", req.name, err)
	}
	defer func() { _ = f.Close() }()

	t := negotiate(req.options, info.Size(), s.Timeout)
	if err := t.send(conn, f, info.Size()); err != nil {
		return fmt.Errorf("%q: %w", req.name, err)
	}
	log.Printf("tftp %s: sent %q", client, req.name)
	return nil
}

// errClient is an ERROR packet: also how firmware ends a request it only made
// to learn the file's size
var errClient = errors.New("aborted by the client")

// awaitAck waits until some of the count blocks following block number after are
// acknowledged, and returns how many. With count 0 it waits for after itself.
func awaitAck(conn *net.UDPConn, after uint16, count int, deadline time.Time) (int, error) {
	if err := conn.SetReadDeadline(deadline); err != nil {
		return 0, err
	}
	buf := make([]byte, 1024)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return 0, err
		}
		if n < 4 {
			continue
		}
		switch binary.BigEndian.Uint16(buf) {
		case opERROR:
			return 0, errClient
		case opACK:
			// Anything else is a duplicate, and answering those would double
			// every following packet. A lost block is sent again on timeout.
			// The numbers wrap, and so does this.
			acked := int(binary.BigEndian.Uint16(buf[2:]) - after)
			if acked <= count && (acked > 0 || count == 0) {
				return acked, nil
			}
		}
	}
}

func (t transfer) send(conn *net.UDPConn, r io.ReaderAt, size int64) error {
	if len(t.oack) > 0 {
		packet := append(binary.BigEndian.AppendUint16(nil, opOACK), t.oack...)
		if err := t.exchange(func() error {
			_, err := conn.Write(packet)
			return err
		}, func(deadline time.Time) error {
			_, err := awaitAck(conn, 0, 0, deadline)
			return err
		}); err != nil {
			return err
		}
	}

	// The last block is the first short one, so there's always one more than
	// fit in full, even if it's empty
	blocks := size/int64(t.block) + 1
	packet := make([]byte, 4+t.block)
	for done := int64(0); done < blocks; {
		count := int(min(int64(t.window), blocks-done))
		if err := t.exchange(func() error {
			for i := range count {
				block := done + int64(i)
				binary.BigEndian.PutUint16(packet, opDATA)
				binary.BigEndian.PutUint16(packet[2:], uint16(block+1))
				n, err := r.ReadAt(packet[4:], block*int64(t.block))
				if err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				if _, err := conn.Write(packet[:4+n]); err != nil {
					return err
				}
			}
			return nil
		}, func(deadline time.Time) error {
			acked, err := awaitAck(conn, uint16(done), count, deadline)
			done += int64(acked)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// exchange sends until the answer is there, up to attempts times
func (t transfer) exchange(send func() error, answer func(deadline time.Time) error) error {
	for range attempts {
		if err := send(); err != nil {
			return err
		}
		if err := answer(time.Now().Add(t.timeout)); !errors.Is(err, os.ErrDeadlineExceeded) {
			return err
		}
	}
	return errors.New("the client stopped answering")
}
