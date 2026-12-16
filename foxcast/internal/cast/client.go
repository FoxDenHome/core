package cast

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Heartbeat timing: pychromecast and Chromium ping every 5 s and give up
// after 30 s of silence. The receiver pings too and expects a PONG.
const (
	heartbeatInterval = 5 * time.Second
	heartbeatTimeout  = 30 * time.Second
)

// Message types (the "type" field of every JSON payload).
const (
	typeConnect        = "CONNECT"
	typeClose          = "CLOSE"
	typePing           = "PING"
	typePong           = "PONG"
	typeGetStatus      = "GET_STATUS"
	typeLaunch         = "LAUNCH"
	typeStop           = "STOP"
	typeReceiverStatus = "RECEIVER_STATUS"
	typeLaunchError    = "LAUNCH_ERROR"
	typeInvalidRequest = "INVALID_REQUEST"
	typeLoad           = "LOAD"
	typePlay           = "PLAY"
	typePause          = "PAUSE"
	typeSeek           = "SEEK"
	typeMediaStatus    = "MEDIA_STATUS"
	typeLoadFailed     = "LOAD_FAILED"
	typeLoadCancelled  = "LOAD_CANCELLED"
	typeInvalidState   = "INVALID_PLAYER_STATE"
	typeError          = "ERROR"
)

// Error is an error reply from the receiver (LAUNCH_ERROR, LOAD_FAILED,
// INVALID_REQUEST, …).
type Error struct {
	Type   string
	Reason string
	// DetailedErrorCode is the Web Receiver's cast.framework.events.DetailedErrorCode
	// (e.g. 311 for an unreachable HLS playlist), when it sent one.
	DetailedErrorCode int
}

func (e *Error) Error() string {
	msg := "cast: " + e.Type
	if e.Reason != "" {
		msg += ": " + e.Reason
	}
	if e.DetailedErrorCode != 0 {
		msg += fmt.Sprintf(" (detailed error %d)", e.DetailedErrorCode)
	}
	return msg
}

// header is the part of a JSON payload every message shares.
type header struct {
	Type              string `json:"type"`
	RequestID         int64  `json:"requestId"`
	Reason            string `json:"reason"`
	DetailedErrorCode int    `json:"detailedErrorCode"`
}

// message is a received JSON message.
type message struct {
	namespace string
	source    string
	header
	payload []byte
}

func (m *message) err() error {
	switch m.Type {
	case typeLaunchError, typeInvalidRequest, typeLoadFailed, typeLoadCancelled, typeInvalidState, typeError:
		return &Error{Type: m.Type, Reason: m.Reason, DetailedErrorCode: m.DetailedErrorCode}
	}
	return nil
}

// Client is a Cast v2 channel to a device.
type Client struct {
	conn     net.Conn
	senderID string
	logf     func(format string, args ...any)

	writeMu sync.Mutex
	nextID  atomic.Int64

	mu          sync.Mutex
	pending     map[int64]chan *message
	subscribers map[int]func(*message)
	nextSub     int
	connected   map[string]bool

	done      chan struct{}
	err       error
	closeOnce sync.Once
}

// Options configure a Client.
type Options struct {
	// Logf, when set, receives a line per message sent and received.
	Logf func(format string, args ...any)
}

// Dial opens the Cast channel to addr ("host:port") and connects to the
// receiver platform.
//
// Cast devices present a self-signed certificate. Chromium checks the device
// instead with the deviceauth challenge against Google's CA; foxCast does
// neither, like pychromecast (see docs/13-google-cast.md).
func Dial(ctx context.Context, addr string, opts Options) (*Client, error) {
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second},
		Config:    &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // see above
	}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("cast: connect %s: %w", addr, err)
	}
	c := newClient(conn, opts)
	if err := c.connect(platformReceiverID); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func newClient(conn net.Conn, opts Options) *Client {
	c := &Client{
		conn:        conn,
		senderID:    defaultSenderID,
		logf:        opts.Logf,
		pending:     make(map[int64]chan *message),
		subscribers: make(map[int]func(*message)),
		connected:   make(map[string]bool),
		done:        make(chan struct{}),
	}
	if c.logf == nil {
		c.logf = func(string, ...any) {}
	}
	go c.readLoop()
	go c.heartbeat()
	return c
}

// RemoteAddr is the device's address.
func (c *Client) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }

// Done is closed when the channel is lost or closed; Err then says why.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err is why the channel ended, once Done is closed.
func (c *Client) Err() error {
	<-c.done
	return c.err
}

// Close closes the channel's virtual connections and the TLS connection.
func (c *Client) Close() error {
	c.mu.Lock()
	ids := make([]string, 0, len(c.connected))
	for id := range c.connected {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	for _, id := range ids {
		_ = c.send(namespaceConnection, id, map[string]any{"type": typeClose})
	}
	c.fail(net.ErrClosed)
	return nil
}

func (c *Client) fail(err error) {
	c.closeOnce.Do(func() {
		c.err = err
		_ = c.conn.Close()
		close(c.done)
	})
}

// connect opens a virtual connection to destination (the platform or an
// app's transport ID), which must precede any other message to it.
func (c *Client) connect(destination string) error {
	c.mu.Lock()
	already := c.connected[destination]
	c.connected[destination] = true
	c.mu.Unlock()
	if already {
		return nil
	}
	return c.send(namespaceConnection, destination, map[string]any{
		"type":      typeConnect,
		"origin":    map[string]any{},
		"userAgent": "foxCast",
		// The fields pychromecast sends; receivers show none of them.
		"senderInfo": map[string]any{
			"sdkType":        2,
			"version":        "foxCast",
			"browserVersion": "foxCast",
			"platform":       4,
			"connectionType": 1,
		},
	})
}

// send writes a JSON message.
func (c *Client) send(namespace, destination string, payload map[string]any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if namespace != namespaceHeartbeat {
		c.logf("cast → %s %s %s", destination, namespace, body)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.done:
		return fmt.Errorf("cast: channel closed: %w", c.err)
	default:
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(heartbeatTimeout))
	return writeFrame(c.conn, &castMessage{
		sourceID:      c.senderID,
		destinationID: destination,
		namespace:     namespace,
		payloadUTF8:   string(body),
	})
}

// request sends payload with a fresh requestId and waits for the reply that
// carries it. An error reply is returned as *Error.
func (c *Client) request(ctx context.Context, namespace, destination string, payload map[string]any) (*message, error) {
	id := c.nextID.Add(1)
	payload["requestId"] = id
	reply := make(chan *message, 1)
	c.mu.Lock()
	c.pending[id] = reply
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if err := c.send(namespace, destination, payload); err != nil {
		return nil, err
	}
	select {
	case m := <-reply:
		if err := m.err(); err != nil {
			return m, err
		}
		return m, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("cast: %s: %w", payload["type"], ctx.Err())
	case <-c.done:
		return nil, fmt.Errorf("cast: %s: channel closed: %w", payload["type"], c.err)
	}
}

// subscribe calls fn for each message that answers no request, from the
// read loop: fn must not block. The returned function unsubscribes.
func (c *Client) subscribe(fn func(*message)) func() {
	c.mu.Lock()
	id := c.nextSub
	c.nextSub++
	c.subscribers[id] = fn
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.subscribers, id)
		c.mu.Unlock()
	}
}

func (c *Client) readLoop() {
	for {
		_ = c.conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
		frame, err := readFrame(c.conn)
		if err != nil {
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				err = errors.New("cast: device stopped answering heartbeats")
			}
			c.fail(err)
			return
		}
		if frame.binary {
			continue // no binary namespaces are used
		}
		m := &message{namespace: frame.namespace, source: frame.sourceID, payload: []byte(frame.payloadUTF8)}
		if err := json.Unmarshal(m.payload, &m.header); err != nil {
			c.logf("cast: ignoring malformed message on %s: %v", frame.namespace, err)
			continue
		}
		if frame.namespace == namespaceHeartbeat {
			if m.Type == typePing {
				_ = c.send(namespaceHeartbeat, frame.sourceID, map[string]any{"type": typePong})
			}
			continue
		}
		c.logf("cast ← %s %s %s", frame.sourceID, frame.namespace, frame.payloadUTF8)
		if frame.namespace == namespaceConnection && m.Type == typeClose {
			c.mu.Lock()
			delete(c.connected, frame.sourceID)
			c.mu.Unlock()
		}
		c.dispatch(m)
	}
}

func (c *Client) dispatch(m *message) {
	c.mu.Lock()
	if m.RequestID != 0 {
		if reply, ok := c.pending[m.RequestID]; ok {
			delete(c.pending, m.RequestID)
			c.mu.Unlock()
			reply <- m
			return
		}
	}
	subscribers := make([]func(*message), 0, len(c.subscribers))
	for _, fn := range c.subscribers {
		subscribers = append(subscribers, fn)
	}
	c.mu.Unlock()
	for _, fn := range subscribers {
		fn(m)
	}
}

func (c *Client) heartbeat() {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			if err := c.send(namespaceHeartbeat, platformReceiverID, map[string]any{"type": typePing}); err != nil {
				c.fail(err)
				return
			}
		}
	}
}
