package relay

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxrun/internal/ws"
)

type msg struct {
	T     string          `json:"t"`
	ID    uint32          `json:"id"`
	Peers []uint32        `json:"peers"`
	From  uint32          `json:"from"`
	D     json.RawMessage `json:"d"`
}

func start(t *testing.T, cfg Config) string {
	t.Helper()
	srv := httptest.NewServer(New(cfg).Handler())
	t.Cleanup(srv.Close)
	return "ws://" + strings.TrimPrefix(srv.URL, "http://")
}

func dial(t *testing.T, base, room string) *ws.Conn {
	t.Helper()
	c, err := ws.Dial(base+"/relay/"+room, "", 4096)
	if err != nil {
		t.Fatalf("dial %s: %v", room, err)
	}
	t.Cleanup(c.Close)
	return c
}

func read(t *testing.T, c *ws.Conn) msg {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, b, err := c.Read()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var m msg
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("bad json %q: %v", b, err)
	}
	return m
}

func TestRoom(t *testing.T) {
	base := start(t, Defaults())
	a := dial(t, base, "ABC")
	if m := read(t, a); m.T != "hello" || m.ID != 1 || len(m.Peers) != 0 {
		t.Fatalf("a hello: %+v", m)
	}
	b := dial(t, base, "ABC")
	if m := read(t, b); m.T != "hello" || m.ID != 2 || len(m.Peers) != 1 || m.Peers[0] != 1 {
		t.Fatalf("b hello: %+v", m)
	}
	if m := read(t, a); m.T != "join" || m.ID != 2 {
		t.Fatalf("a join: %+v", m)
	}
	// Another room hears nothing of this one.
	other := dial(t, base, "XYZ")
	read(t, other)

	if err := b.WriteText([]byte(` {"k":"s","x":1} `)); err != nil {
		t.Fatal(err)
	}
	m := read(t, a)
	if m.T != "msg" || m.From != 2 || string(m.D) != `{"k":"s","x":1}` {
		t.Fatalf("a msg: %+v %s", m, m.D)
	}

	// Not objects, or not JSON: dropped. Spoofing the sender stays inside "d".
	for _, bad := range []string{`[1]`, `{"x":`, `"s"`, `1,"from":9`} {
		_ = b.WriteText([]byte(bad))
	}
	_ = b.WriteText([]byte(`{"from":9}`))
	if m := read(t, a); m.From != 2 || string(m.D) != `{"from":9}` {
		t.Fatalf("a after junk: %+v %s", m, m.D)
	}

	b.Close()
	if m := read(t, a); m.T != "leave" || m.ID != 2 {
		t.Fatalf("a leave: %+v", m)
	}
	_ = other.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, b, err := other.Read(); err == nil {
		t.Fatalf("other room got %s", b)
	}
}

func TestLimits(t *testing.T) {
	cfg := Defaults()
	cfg.MaxPerRoom = 2
	cfg.Origins = []string{"doridian.net"}
	base := start(t, cfg)
	dial(t, base, "R")
	dial(t, base, "R")
	if _, err := ws.Dial(base+"/relay/R", "", 4096); err == nil {
		t.Fatal("third player got into a room of two")
	}
	if _, err := ws.Dial(base+"/relay/lower", "", 4096); err == nil {
		t.Fatal("bad room name accepted")
	}
	if _, err := ws.Dial(base+"/relay/O", "https://evil.example", 4096); err == nil {
		t.Fatal("foreign origin accepted")
	}
	c, err := ws.Dial(base+"/relay/O", "https://doridian.net", 4096)
	if err != nil {
		t.Fatalf("own origin refused: %v", err)
	}
	c.Close()
}

func TestTooBig(t *testing.T) {
	base := start(t, Defaults())
	a := dial(t, base, "BIG")
	read(t, a)
	_ = a.WriteText([]byte(`{"x":"` + strings.Repeat("a", 2000) + `"}`))
	_ = a.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := a.Read(); err == nil {
		t.Fatal("connection survived an oversized message")
	}
}
