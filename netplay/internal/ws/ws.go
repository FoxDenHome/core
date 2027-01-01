// Package ws is the little of WebSocket (RFC 6455) a netplay server
// needs: messages up to a size limit, pings, and closing. Both ends are
// here: the server's Upgrade, and Dial for tests. (foxrun/internal/ws's twin.)
package ws

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const guid = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// Opcodes.
const (
	opCont   = 0x0
	OpText   = 0x1
	OpBinary = 0x2
	opClose  = 0x8
	opPing   = 0x9
	opPong   = 0xa
)

// Close codes.
const (
	CloseNormal   = 1000
	CloseProtocol = 1002
	CloseTooBig   = 1009
)

var (
	ErrTooBig   = errors.New("ws: message too big")
	ErrProtocol = errors.New("ws: protocol error")
)

// Conn is one WebSocket connection. Reads come from one goroutine; writes
// may come from any.
type Conn struct {
	nc     net.Conn
	br     *bufio.Reader
	client bool // a client masks what it sends, a server does not
	limit  int

	wmu    sync.Mutex
	closed bool
}

func acceptKey(key string) string {
	h := sha1.Sum([]byte(key + guid))
	return base64.StdEncoding.EncodeToString(h[:])
}

func headerHas(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// Upgrade turns the request into a WebSocket connection, taking messages of
// up to `limit` bytes. On failure it has already answered the request.
func Upgrade(w http.ResponseWriter, r *http.Request, limit int) (*Conn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if r.Method != http.MethodGet || !headerHas(r.Header, "Connection", "upgrade") || !headerHas(r.Header, "Upgrade", "websocket") {
		http.Error(w, "websocket only", http.StatusUpgradeRequired)
		return nil, ErrProtocol
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		http.Error(w, "unsupported websocket version", http.StatusBadRequest)
		return nil, ErrProtocol
	}
	if k, err := base64.StdEncoding.DecodeString(key); err != nil || len(k) != 16 {
		http.Error(w, "bad websocket key", http.StatusBadRequest)
		return nil, ErrProtocol
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "cannot upgrade", http.StatusInternalServerError)
		return nil, ErrProtocol
	}
	nc, brw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + acceptKey(key) + "\r\n\r\n"
	if _, err := nc.Write([]byte(resp)); err != nil {
		nc.Close()
		return nil, err
	}
	return &Conn{nc: nc, br: brw.Reader, limit: limit}, nil
}

// Dial opens a client connection to ws://host/path (no TLS: for tests).
func Dial(url string, origin string, limit int) (*Conn, error) {
	rest, ok := strings.CutPrefix(url, "ws://")
	if !ok {
		return nil, fmt.Errorf("ws: only ws:// URLs: %q", url)
	}
	host, path, _ := strings.Cut(rest, "/")
	nc, err := net.Dial("tcp", host)
	if err != nil {
		return nil, err
	}
	var k [16]byte
	_, _ = rand.Read(k[:])
	key := base64.StdEncoding.EncodeToString(k[:])
	req := "GET /" + path + " HTTP/1.1\r\nHost: " + host + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + key + "\r\n"
	if origin != "" {
		req += "Origin: " + origin + "\r\n"
	}
	if _, err := nc.Write([]byte(req + "\r\n")); err != nil {
		nc.Close()
		return nil, err
	}
	br := bufio.NewReader(nc)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		nc.Close()
		return nil, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != acceptKey(key) {
		nc.Close()
		return nil, fmt.Errorf("ws: handshake refused: %s", resp.Status)
	}
	return &Conn{nc: nc, br: br, client: true, limit: limit}, nil
}

// SetReadDeadline bounds the next Read.
func (c *Conn) SetReadDeadline(t time.Time) error {
	return c.nc.SetReadDeadline(t)
}

// RemoteAddr is the peer's address.
func (c *Conn) RemoteAddr() net.Addr {
	return c.nc.RemoteAddr()
}

// Read returns the next data message, answering pings on the way. It returns
// io.EOF once the peer closes.
func (c *Conn) Read() (op byte, msg []byte, err error) {
	op = 0
	for {
		fin, fop, payload, err := c.readFrame()
		if err != nil {
			if errors.Is(err, ErrTooBig) {
				c.CloseWith(CloseTooBig)
			} else if errors.Is(err, ErrProtocol) {
				c.CloseWith(CloseProtocol)
			}
			return 0, nil, err
		}
		switch fop {
		case opPing:
			if err := c.write(opPong, payload); err != nil {
				return 0, nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			c.CloseWith(CloseNormal)
			return 0, nil, io.EOF
		case opCont:
			if op == 0 {
				c.CloseWith(CloseProtocol)
				return 0, nil, ErrProtocol
			}
		case OpText, OpBinary:
			if op != 0 {
				c.CloseWith(CloseProtocol)
				return 0, nil, ErrProtocol
			}
			op = fop
		default:
			c.CloseWith(CloseProtocol)
			return 0, nil, ErrProtocol
		}
		if len(msg)+len(payload) > c.limit {
			c.CloseWith(CloseTooBig)
			return 0, nil, ErrTooBig
		}
		msg = append(msg, payload...)
		if fin {
			return op, msg, nil
		}
	}
}

func (c *Conn) readFrame() (fin bool, op byte, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return
	}
	fin = h[0]&0x80 != 0
	op = h[0] & 0x0f
	masked := h[1]&0x80 != 0
	if h[0]&0x70 != 0 || masked == c.client {
		// No extensions; clients must mask, servers must not.
		return false, 0, nil, ErrProtocol
	}
	n := uint64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	if op >= opClose && (n > 125 || !fin) {
		return false, 0, nil, ErrProtocol
	}
	if n > uint64(c.limit) {
		return false, 0, nil, ErrTooBig
	}
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, mask[:]); err != nil {
			return
		}
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return
}

func (c *Conn) write(op byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return net.ErrClosed
	}
	return c.writeLocked(op, payload)
}

func (c *Conn) writeLocked(op byte, payload []byte) error {
	buf := make([]byte, 0, 14+len(payload))
	buf = append(buf, 0x80|op)
	var maskBit byte
	if c.client {
		maskBit = 0x80
	}
	switch n := len(payload); {
	case n < 126:
		buf = append(buf, maskBit|byte(n))
	case n <= 0xffff:
		buf = append(buf, maskBit|126)
		buf = binary.BigEndian.AppendUint16(buf, uint16(n))
	default:
		buf = append(buf, maskBit|127)
		buf = binary.BigEndian.AppendUint64(buf, uint64(n))
	}
	if c.client {
		var mask [4]byte
		_, _ = rand.Read(mask[:])
		buf = append(buf, mask[:]...)
		for i, b := range payload {
			buf = append(buf, b^mask[i%4])
		}
	} else {
		buf = append(buf, payload...)
	}
	_ = c.nc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := c.nc.Write(buf)
	return err
}

// WriteText sends one text message.
func (c *Conn) WriteText(msg []byte) error {
	return c.write(OpText, msg)
}

// WriteBinary sends one binary message.
func (c *Conn) WriteBinary(msg []byte) error {
	return c.write(OpBinary, msg)
}

// Ping sends a ping; the peer's pong is swallowed by Read.
func (c *Conn) Ping() error {
	return c.write(opPing, nil)
}

// CloseWith sends a close frame with `code` (best effort) and drops the connection.
func (c *Conn) CloseWith(code int) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return
	}
	_ = c.writeLocked(opClose, binary.BigEndian.AppendUint16(nil, uint16(code)))
	c.closed = true
	c.nc.Close()
}

// Close closes normally.
func (c *Conn) Close() {
	c.CloseWith(CloseNormal)
}
