package signal

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FoxDenHome/core/netplay/internal/ws"
)

func start(t *testing.T, cfg Config) (base string, srv *Server) {
	t.Helper()
	srv = New(cfg)
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	return "ws://" + strings.TrimPrefix(hs.URL, "http://"), srv
}

type client struct {
	t    *testing.T
	conn *ws.Conn
	id   string
}

func dial(t *testing.T, base, path string) *client {
	t.Helper()
	conn, err := ws.Dial(base+path, "", 1<<16)
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	t.Cleanup(conn.Close)
	c := &client{t: t, conn: conn}
	c.id = c.expect("IdAssigned")
	if len(c.id) != 36 {
		t.Fatalf("id %q isn't a UUID", c.id)
	}
	return c
}

func (c *client) read() map[string]json.RawMessage {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, b, err := c.conn.Read()
	if err != nil {
		c.t.Fatalf("read: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		c.t.Fatalf("bad json %q: %v", b, err)
	}
	return m
}

// expect reads an event of `kind` carrying a peer id, and returns the id.
func (c *client) expect(kind string) string {
	c.t.Helper()
	m := c.read()
	var id string
	if err := json.Unmarshal(m[kind], &id); err != nil {
		c.t.Fatalf("want %s, got %v", kind, m)
	}
	return id
}

func (c *client) expectSignal(from, data string) {
	c.t.Helper()
	m := c.read()
	var s struct {
		Sender string          `json:"sender"`
		Data   json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(m["Signal"], &s); err != nil || s.Sender != from || string(s.Data) != data {
		c.t.Fatalf("want a signal from %s with %s, got %v", from, data, m)
	}
}

// expectNothing checks nothing comes for a moment (a KeepAlive's round trip
// would not be answered either, so a short wait is all there is).
func (c *client) expectNothing() {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if _, b, err := c.conn.Read(); err == nil {
		c.t.Fatalf("want nothing, got %s", b)
	}
}

func (c *client) expectClosed() {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, b, err := c.conn.Read(); err == nil {
		c.t.Fatalf("want the connection closed, got %s", b)
	}
}

func (c *client) signal(to, data string) {
	c.t.Helper()
	if err := c.conn.WriteText([]byte(`{"Signal":{"receiver":"` + to + `","data":` + data + `}}`)); err != nil {
		c.t.Fatal(err)
	}
}

func TestMesh(t *testing.T) {
	base, srv := start(t, Defaults())
	a := dial(t, base, "/fuse64/ROOM1")
	b := dial(t, base, "/fuse64/ROOM1?next=4")
	if got := a.expect("NewPeer"); got != b.id {
		t.Fatalf("a heard of %s, want b %s", got, b.id)
	}
	c := dial(t, base, "/fuse64/ROOM1")
	a.expect("NewPeer")
	b.expect("NewPeer")

	_ = b.conn.WriteText([]byte(`"KeepAlive"`))
	b.signal(a.id, `{"Offer":"sdp"}`)
	a.expectSignal(b.id, `{"Offer":"sdp"}`)
	a.signal(c.id, `{"IceCandidate":"x"}`)
	c.expectSignal(a.id, `{"IceCandidate":"x"}`)

	b.conn.Close()
	if got := a.expect("PeerLeft"); got != b.id {
		t.Fatalf("a heard %s left, want b %s", got, b.id)
	}
	if got := c.expect("PeerLeft"); got != b.id {
		t.Fatalf("c heard %s left, want b %s", got, b.id)
	}
	a.conn.Close()
	c.expect("PeerLeft")
	c.conn.Close()
	waitConns(t, srv, 0)
	if rooms, _ := srv.Stats(); rooms != 0 {
		t.Fatalf("%d rooms left", rooms)
	}
}

// waitConns waits for the server to have `want` connections.
func waitConns(t *testing.T, srv *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, conns := srv.Stats()
		if conns == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connections, want %d", conns, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStar(t *testing.T) {
	base, _ := start(t, Defaults())
	early := dial(t, base, "/megafuse/island")
	host := dial(t, base, "/megafuse/island~host")
	if got := host.expect("NewPeer"); got != early.id {
		t.Fatalf("host heard of %s, want %s", got, early.id)
	}
	late := dial(t, base, "/megafuse/island")
	if got := host.expect("NewPeer"); got != late.id {
		t.Fatalf("host heard of %s, want %s", got, late.id)
	}
	early.expectNothing() // clients don't hear of each other

	// A second host is turned away.
	second := dial(t, base, "/megafuse/island~host")
	second.expectClosed()

	host.signal(late.id, `{"Offer":"o"}`)
	late.expectSignal(host.id, `{"Offer":"o"}`)
	late.signal(host.id, `{"Answer":"a"}`)
	host.expectSignal(late.id, `{"Answer":"a"}`)
	// Not between clients.
	late.signal(early.id, `{"Offer":"no"}`)
	early.expectNothing()

	late.conn.Close()
	if got := host.expect("PeerLeft"); got != late.id {
		t.Fatalf("host heard %s left, want %s", got, late.id)
	}
	host.conn.Close()
	if got := early.expect("PeerLeft"); got != host.id {
		t.Fatalf("client heard %s left, want the host %s", got, host.id)
	}
	// It stays for a new host.
	again := dial(t, base, "/megafuse/island~host")
	if got := again.expect("NewPeer"); got != early.id {
		t.Fatalf("new host heard of %s, want %s", got, early.id)
	}
}

func TestGamesApart(t *testing.T) {
	base, _ := start(t, Defaults())
	a := dial(t, base, "/fuse64/same")
	dial(t, base, "/vacationdestination/same~host")
	a.expectNothing()
	dial(t, base, "/vacationdestination/same")
	a.expectNothing()
}

func TestLimits(t *testing.T) {
	cfg := Defaults()
	cfg.MaxPerRoom = 2
	cfg.MaxPerIP = 3
	base, srv := start(t, cfg)
	dial(t, base, "/fuse64/r")
	dial(t, base, "/fuse64/r")
	full := dial(t, base, "/fuse64/r")
	full.expectClosed()
	waitConns(t, srv, 2) // its slot back
	dial(t, base, "/fuse64/other")
	if _, err := ws.Dial(base+"/fuse64/third", "", 1<<16); err == nil {
		t.Fatal("a fourth connection from one address was let in")
	}
}

func TestPaths(t *testing.T) {
	base, _ := start(t, Defaults())
	httpBase := "http" + strings.TrimPrefix(base, "ws")
	for path, want := range map[string]int{
		"/":                  http.StatusOK,
		"/nope/room":         http.StatusNotFound,
		"/fuse64/":           http.StatusBadRequest,
		"/fuse64/a%20b":      http.StatusBadRequest,
		"/megafuse/~host":    http.StatusBadRequest,
		"/fuse64/plain-http": http.StatusUpgradeRequired,
	} {
		resp, err := http.Get(httpBase + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}
