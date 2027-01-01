package meet

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"net/netip"
	"sort"
	"sync"
	"time"
)

// A peer is somebody's end of a path to here: a UDP address, or a browser's connection.
type peer interface {
	send(datagram []byte)
	// key tells it from all others, by what it is and where
	key() string
	// host is what the limits count by: an IPv4 address, or an IPv6 network of 64 bits
	host() string
	// address is where another player can try to reach it directly; none for a browser
	address() netip.AddrPort
}

// Limits are for what strangers can use up here.
type Limits struct {
	Games        int           // at once
	connections  int           // of browsers, at once
	ofAddress    int           // of them from one address
	gamesOfHost  int           // from one address
	guests       int           // of one game
	guestsOfHost int           // from one address, in all games
	silence      time.Duration // after which a game or a guest is forgotten
	bytes        float64       // a second through here, for each guest and direction
	burst        float64
}

// Usual are the limits for a server on the internet.
var Usual = Limits{Games: 2000, connections: 1024, ofAddress: 32, gamesOfHost: 8, guests: 32, guestsOfHost: 32, silence: 30 * time.Second,
	bytes: 128 << 10, burst: 1 << 20}

type game struct {
	room     uint64 // the host's secret
	code     string
	host     peer
	isListed bool
	name     string
	version  string
	seen     time.Time
	guests   map[uint64]*guest
}

type guest struct {
	client uint64
	game   *game
	peer   peer
	seen   time.Time
	in     bucket // from the guest
	out    bucket // to it
}

// A bucket lets so much through in a while, and more only after a pause.
type bucket struct {
	left float64
	at   time.Time
}

func (b *bucket) take(size int, now time.Time, l *Limits) bool {
	if b.at.IsZero() {
		b.left = l.burst
	} else {
		b.left = min(l.burst, b.left+now.Sub(b.at).Seconds()*l.bytes)
	}
	b.at = now
	if b.left < float64(size) {
		return false
	}
	b.left -= float64(size)
	return true
}

// A Server has the games and who is in them. Serve it by ServeUDP, as an http.Handler for WebSockets, or both.
type Server struct {
	limits Limits
	now    func() time.Time
	secret [32]byte

	lock   sync.Mutex
	codes  map[string]*game
	rooms  map[uint64]*game
	guests map[uint64]*guest
	// how many games and guests an address has
	gamesOf, guestsOf map[string]int
	// browsers' connections, and how many an address has
	connections   int
	connectionsOf map[string]int
}

// New makes a server, which forgets by itself who has been silent for too long.
func New(l Limits) *Server {
	s := newServer(l)
	go func() {
		for range time.Tick(5 * time.Second) {
			s.tidy()
		}
	}()
	return s
}

func newServer(l Limits) *Server {
	s := &Server{limits: l, now: time.Now, codes: map[string]*game{}, rooms: map[uint64]*game{}, guests: map[uint64]*guest{},
		gamesOf: map[string]int{}, guestsOf: map[string]int{}, connectionsOf: map[string]int{}}
	_, _ = rand.Read(s.secret[:])
	return s
}

// proof is a number that only who gets datagrams at that address can know, so that nobody has the server write to
// somebody else, or opens games in their name. It changes every minute, and the last one is still good.
func (s *Server) proof(p peer, minute int64) uint64 {
	mac := hmac.New(sha256.New, s.secret[:])
	mac.Write(binary.LittleEndian.AppendUint64(nil, uint64(minute)))
	mac.Write([]byte(p.key()))
	return binary.LittleEndian.Uint64(mac.Sum(nil)) | 1
}

func (s *Server) isProved(p peer, proof uint64) bool {
	minute := s.now().Unix() / 60
	if proof == s.proof(p, minute) || proof == s.proof(p, minute-1) {
		return true
	}
	w := begin(kindProve)
	w.u64(s.proof(p, minute))
	p.send(w)
	return false
}

// hear takes one datagram. What makes no sense is dropped without an answer.
func (s *Server) hear(p peer, data []byte) {
	if len(data) < headerSize || len(data) > largestDatagram || data[0] != 'T' || data[1] != 'D' || data[2] != protocolVersion {
		return
	}
	r := &reader{rest: data[headerSize:]}
	s.lock.Lock()
	defer s.lock.Unlock()
	switch data[3] {
	case kindOpen:
		s.open(p, r)
	case kindClose:
		if g := s.rooms[r.u64()]; r.err == nil && g != nil {
			s.forget(g)
		}
	case kindList:
		s.list(p, r)
	case kindAsk:
		s.ask(p, r)
	case kindThrough:
		s.through(p, r, data)
	}
}

// open makes a game, or says that it's still there, which a host does every few seconds.
func (s *Server) open(p peer, r *reader) {
	proof, room := r.u64(), r.u64()
	isListed, name, version := r.u8() != 0, r.text(longestName), r.text(longestVersion)
	if r.err != nil || room == 0 || name == "" || !s.isProved(p, proof) {
		return
	}
	g := s.rooms[room]
	if g == nil {
		if len(s.rooms) >= s.limits.Games || s.gamesOf[p.host()] >= s.limits.gamesOfHost {
			return
		}
		g = &game{room: room, code: s.newCode(), host: p, guests: map[uint64]*guest{}}
		s.rooms[room], s.codes[g.code] = g, g
		s.gamesOf[p.host()]++
	} else if g.host.key() != p.key() { // its address has changed
		s.less(s.gamesOf, g.host.host())
		s.gamesOf[p.host()]++
		g.host = p
	}
	g.isListed, g.name, g.version, g.seen = isListed, name, version, s.now()
	w := begin(kindOpened)
	w.u64(room)
	w.text(g.code)
	w.text(addressText(p))
	p.send(w)
}

// Without letters and digits that look alike. Who knows the code of a game that isn't listed may join it.
const codeLetters = "abcdefghijkmnpqrstuvwxyz23456789"

func (s *Server) newCode() string {
	for {
		code := make([]byte, codeLength)
		_, _ = rand.Read(code)
		for i := range code {
			code[i] = codeLetters[int(code[i])%len(codeLetters)]
		}
		if s.codes[string(code)] == nil {
			return string(code)
		}
	}
}

func (s *Server) list(p peer, r *reader) {
	proof, number, from := r.u64(), r.u32(), int(r.u16())
	if r.err != nil || !s.isProved(p, proof) {
		return
	}
	var listed []*game
	for _, g := range s.codes {
		if g.isListed {
			listed = append(listed, g)
		}
	}
	sort.Slice(listed, func(i, j int) bool { return listed[i].code < listed[j].code })
	w := begin(kindGames)
	w.u32(number)
	w.u16(uint16(from))
	w.u16(uint16(len(listed)))
	for ; from < len(listed); from++ {
		g := listed[from]
		if len(w)+3+len(g.code)+len(g.name)+len(g.version) > largestDatagram {
			break
		}
		w.text(g.code)
		w.text(g.name)
		w.text(g.version)
	}
	p.send(w)
}

// ask brings a guest and a host together: each is told the other's address, and both try it. Until that works, and if it
// never does, they write through here.
func (s *Server) ask(p peer, r *reader) {
	proof, client, code := r.u64(), r.u64(), r.text(codeLength)
	if r.err != nil || client == 0 || !s.isProved(p, proof) {
		return
	}
	g := s.codes[code]
	if g == nil {
		p.send(meet(client, false, ""))
		return
	}
	one := s.guests[client]
	if one == nil {
		if len(g.guests) >= s.limits.guests || s.guestsOf[p.host()] >= s.limits.guestsOfHost {
			p.send(meet(client, false, ""))
			return
		}
		one = &guest{client: client, game: g, peer: p}
		s.guests[client], g.guests[client] = one, one
		s.guestsOf[p.host()]++
	} else if one.game != g {
		return
	} else if one.peer.key() != p.key() {
		s.less(s.guestsOf, one.peer.host())
		s.guestsOf[p.host()]++
		one.peer = p
	}
	one.seen = s.now()
	p.send(meet(client, true, addressText(g.host)))
	g.host.send(meet(client, true, addressText(p)))
}

func meet(client uint64, isThere bool, address string) writer {
	w := begin(kindMeet)
	w.u64(client)
	if isThere {
		w.u8(1)
	} else {
		w.u8(0)
	}
	w.text(address)
	return w
}

// through hands a datagram on as it is, to the other of the two.
func (s *Server) through(p peer, r *reader, data []byte) {
	one := s.guests[r.u64()]
	if r.err != nil || one == nil {
		return
	}
	now := s.now()
	switch p.key() {
	case one.peer.key():
		if one.in.take(len(data), now, &s.limits) {
			one.seen = now
			one.game.host.send(data)
		}
	case one.game.host.key():
		if one.out.take(len(data), now, &s.limits) {
			one.peer.send(data)
		}
	}
}

func addressText(p peer) string {
	if a := p.address(); a.IsValid() {
		return a.String()
	}
	return ""
}

func (s *Server) less(counts map[string]int, host string) {
	if counts[host]--; counts[host] <= 0 {
		delete(counts, host)
	}
}

func (s *Server) forget(g *game) {
	for _, one := range g.guests {
		s.forgetGuest(one)
	}
	s.less(s.gamesOf, g.host.host())
	delete(s.rooms, g.room)
	delete(s.codes, g.code)
}

func (s *Server) forgetGuest(one *guest) {
	s.less(s.guestsOf, one.peer.host())
	delete(s.guests, one.client)
	delete(one.game.guests, one.client)
}

// tidy forgets who has been silent for too long.
func (s *Server) tidy() {
	s.lock.Lock()
	defer s.lock.Unlock()
	now := s.now()
	for _, g := range s.rooms {
		if now.Sub(g.seen) > s.limits.silence {
			s.forget(g)
			continue
		}
		for _, one := range g.guests {
			if now.Sub(one.seen) > s.limits.silence {
				s.forgetGuest(one)
			}
		}
	}
}
