package meet

import (
	"math/rand"
	"net/netip"
	"testing"
	"time"
)

type testPeer struct {
	name string
	at   string
	got  [][]byte
}

func (p *testPeer) send(d []byte) { p.got = append(p.got, append([]byte(nil), d...)) }
func (p *testPeer) key() string   { return p.name }
func (p *testPeer) host() string  { return p.address().Addr().String() }
func (p *testPeer) address() netip.AddrPort {
	return netip.MustParseAddrPort(p.at)
}

// last is the newest datagram of this kind, without its header.
func (p *testPeer) last(t *testing.T, kind byte) *reader {
	t.Helper()
	for i := len(p.got) - 1; i >= 0; i-- {
		if p.got[i][3] == kind {
			return &reader{rest: p.got[i][headerSize:]}
		}
	}
	t.Fatalf("%s got none of kind %d", p.name, kind)
	return nil
}

// proved sends what make gives for a proof, first without one.
func proved(t *testing.T, s *Server, p *testPeer, make func(proof uint64) writer) {
	t.Helper()
	s.hear(p, make(0))
	s.hear(p, make(p.last(t, kindProve).u64()))
}

func openGame(t *testing.T, s *Server, p *testPeer, room uint64, listed byte, name string) string {
	t.Helper()
	proved(t, s, p, func(proof uint64) writer {
		w := begin(kindOpen)
		w.u64(proof)
		w.u64(room)
		w.u8(listed)
		w.text(name)
		w.text("v1")
		return w
	})
	r := p.last(t, kindOpened)
	if r.u64() != room {
		t.Fatal("another room")
	}
	code := r.text(codeLength)
	if address := r.text(64); r.err != nil || address != p.at {
		t.Fatalf("address %q, %v", address, r.err)
	}
	return code
}

func askFor(t *testing.T, s *Server, p *testPeer, client uint64, code string) {
	t.Helper()
	proved(t, s, p, func(proof uint64) writer {
		w := begin(kindAsk)
		w.u64(proof)
		w.u64(client)
		w.text(code)
		return w
	})
}

func throughOf(client uint64, size int) writer {
	w := begin(kindThrough)
	w.u64(client)
	return append(w, make([]byte, size)...)
}

func count(p *testPeer, kind byte) int {
	n := 0
	for _, d := range p.got {
		if d[3] == kind {
			n++
		}
	}
	return n
}

func TestGame(t *testing.T) {
	s := newServer(Usual)
	now := time.Now()
	s.now = func() time.Time { return now }
	host := &testPeer{name: "host", at: "192.0.2.1:1000"}
	guest := &testPeer{name: "guest", at: "192.0.2.2:2000"}
	stranger := &testPeer{name: "stranger", at: "192.0.2.3:3000"}
	code := openGame(t, s, host, 7, 1, "A game")
	hidden := openGame(t, s, host, 8, 0, "Another")

	proved(t, s, guest, func(proof uint64) writer {
		w := begin(kindList)
		w.u64(proof)
		w.u32(99)
		w.u16(0)
		return w
	})
	r := guest.last(t, kindGames)
	if r.u32() != 99 || r.u16() != 0 || r.u16() != 1 || r.text(99) != code || r.text(99) != "A game" || r.text(99) != "v1" || len(r.rest) != 0 {
		t.Fatal("another list")
	}

	askFor(t, s, guest, 5, hidden)
	for _, each := range []struct{ p, other *testPeer }{{guest, host}, {host, guest}} {
		if r := each.p.last(t, kindMeet); r.u64() != 5 || r.u8() != 1 || r.text(64) != each.other.at {
			t.Fatalf("%s isn't told of the other", each.p.name)
		}
	}
	s.hear(guest, throughOf(5, 100))
	s.hear(host, throughOf(5, 50))
	s.hear(stranger, throughOf(5, 100)) // knows the number, but not from there
	s.hear(guest, throughOf(6, 100))
	if count(host, kindThrough) != 1 || count(guest, kindThrough) != 1 {
		t.Fatal("not one each through")
	}

	askFor(t, s, stranger, 9, "nosuchgame")
	if r := stranger.last(t, kindMeet); r.u64() != 9 || r.u8() != 0 {
		t.Fatal("a game that isn't there")
	}

	now = now.Add(Usual.silence + time.Second)
	s.tidy()
	if len(s.rooms)+len(s.codes)+len(s.guests)+len(s.gamesOf)+len(s.guestsOf) != 0 {
		t.Fatal("something is left")
	}
}

func TestProofIsForOneAddress(t *testing.T) {
	s := newServer(Usual)
	a, b := &testPeer{name: "a", at: "192.0.2.1:1"}, &testPeer{name: "b", at: "192.0.2.2:1"}
	w := begin(kindAsk)
	w.u64(0)
	w.u64(1)
	w.text("x")
	s.hear(a, w)
	w = begin(kindAsk)
	w.u64(a.last(t, kindProve).u64())
	w.u64(1)
	w.text("x")
	s.hear(b, w)
	if count(b, kindMeet) != 0 || count(b, kindProve) != 1 {
		t.Fatal("another's proof was good")
	}
}

func TestLimits(t *testing.T) {
	l := Usual
	s := newServer(l)
	now := time.Now()
	s.now = func() time.Time { return now }
	host := &testPeer{name: "host", at: "192.0.2.1:1"}
	guest := &testPeer{name: "guest", at: "192.0.2.2:1"}
	var code string
	for i := range l.gamesOfHost {
		code = openGame(t, s, host, uint64(i+1), 1, "A game")
	}
	w := begin(kindOpen)
	w.u64(host.last(t, kindProve).u64())
	w.u64(1000)
	w.u8(1)
	w.text("One more")
	w.text("v1")
	s.hear(host, w)
	if len(s.rooms) != l.gamesOfHost {
		t.Fatal("too many games")
	}
	askFor(t, s, guest, 5, code)
	for range 10000 {
		s.hear(guest, throughOf(5, 1000))
	}
	if n := count(host, kindThrough); n > int(l.burst)/1000 {
		t.Fatalf("%d went through at once", n)
	}
	now = now.Add(time.Second)
	before := count(host, kindThrough)
	for range 10000 {
		s.hear(guest, throughOf(5, 1000))
	}
	if n := count(host, kindThrough) - before; n < 100 || n > int(l.bytes)/1000 {
		t.Fatalf("%d went through in a second", n)
	}
}

func TestNonsense(t *testing.T) {
	s := newServer(Usual)
	p := &testPeer{name: "p", at: "192.0.2.1:1"}
	random := rand.New(rand.NewSource(1))
	proof := s.proof(p, s.now().Unix()/60)
	for range 300000 {
		w := begin(byte(60 + random.Intn(16)))
		if random.Intn(4) != 0 {
			w.u64(proof)
		}
		for n := random.Intn(40); n > 0; n-- {
			w.u8(byte(random.Intn(1 << random.Intn(9))))
		}
		s.hear(p, w)
	}
	for _, d := range p.got {
		if len(d) > largestDatagram {
			t.Fatal("too large an answer")
		}
	}
}
