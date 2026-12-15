// Package relay passes fox.run players' messages around a room. It knows
// nothing of the game: a room is the people connected to the same code, and
// each JSON object one of them sends goes to all the others, tagged with the
// sender's id. Rooms exist while someone is in them.
//
// Server to client:
//
//	{"t":"hello","id":3,"peers":[1,2]}  on joining: your id, who is here
//	{"t":"join","id":4}                 someone joined
//	{"t":"leave","id":4}                someone left
//	{"t":"msg","from":1,"d":{...}}      what someone sent
package relay

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/FoxDenHome/core/foxrun/internal/ws"
)

// Config limits what the relay takes.
type Config struct {
	MaxConns   int      // across all rooms
	MaxPerRoom int      // players in a room
	MaxMsg     int      // bytes in a message
	Rate       float64  // messages per second a client may send, sustained
	Burst      float64  // and in a burst
	Origins    []string // hosts pages may connect from (none: any)
	IdleAfter  time.Duration
	PingEvery  time.Duration
}

// Defaults are sane limits for a small game.
func Defaults() Config {
	return Config{
		MaxConns:   256,
		MaxPerRoom: 8,
		MaxMsg:     1024,
		Rate:       30,
		Burst:      60,
		IdleAfter:  60 * time.Second,
		PingEvery:  25 * time.Second,
	}
}

var roomRe = regexp.MustCompile(`^[A-Z0-9]{1,16}$`)

// Relay is an http.Handler for GET /relay/{room}.
type Relay struct {
	cfg Config

	mu    sync.Mutex
	rooms map[string]*room
	conns int
}

type room struct {
	next    uint32
	clients map[uint32]*client
}

type client struct {
	id   uint32
	conn *ws.Conn
	out  chan []byte
}

// New makes a relay.
func New(cfg Config) *Relay {
	return &Relay{cfg: cfg, rooms: map[string]*room{}}
}

// Handler routes /relay/{room} to the relay.
func (r *Relay) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /relay/{room}", r.serve)
	return mux
}

func (r *Relay) originOK(origin string) bool {
	if origin == "" || len(r.cfg.Origins) == 0 {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	for _, o := range r.cfg.Origins {
		if u.Host == o {
			return true
		}
	}
	return false
}

// Rooms reports how many rooms and connections there are.
func (r *Relay) Rooms() (rooms, conns int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.rooms), r.conns
}

func (r *Relay) serve(w http.ResponseWriter, req *http.Request) {
	name := req.PathValue("room")
	if !roomRe.MatchString(name) {
		http.Error(w, "bad room", http.StatusBadRequest)
		return
	}
	if !r.originOK(req.Header.Get("Origin")) {
		http.Error(w, "bad origin", http.StatusForbidden)
		return
	}
	// Check for room before upgrading (join checks again, for real).
	r.mu.Lock()
	full := r.conns >= r.cfg.MaxConns || (r.rooms[name] != nil && len(r.rooms[name].clients) >= r.cfg.MaxPerRoom)
	r.mu.Unlock()
	if full {
		http.Error(w, "full", http.StatusServiceUnavailable)
		return
	}
	conn, err := ws.Upgrade(w, req, r.cfg.MaxMsg)
	if err != nil {
		return
	}
	c := &client{conn: conn, out: make(chan []byte, 64)}
	peers, ok := r.join(name, c)
	if !ok {
		conn.CloseWith(1013) // try again later
		return
	}
	defer r.leave(name, c)

	done := make(chan struct{})
	defer close(done)
	go c.writer(done, r.cfg.PingEvery)

	hello, _ := json.Marshal(struct {
		T     string   `json:"t"`
		ID    uint32   `json:"id"`
		Peers []uint32 `json:"peers"`
	}{"hello", c.id, peers})
	c.send(hello)
	r.broadcast(name, c, event("join", c.id))

	tokens := r.cfg.Burst
	last := time.Now()
	prefix := []byte(`{"t":"msg","from":` + strconv.FormatUint(uint64(c.id), 10) + `,"d":`)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(r.cfg.IdleAfter))
		op, msg, err := conn.Read()
		if err != nil {
			return
		}
		now := time.Now()
		tokens = min(r.cfg.Burst, tokens+now.Sub(last).Seconds()*r.cfg.Rate)
		last = now
		if tokens < 1 {
			continue // too chatty: dropped
		}
		tokens--
		msg = bytes.TrimSpace(msg)
		if op != ws.OpText || len(msg) == 0 || msg[0] != '{' || !json.Valid(msg) {
			continue
		}
		out := make([]byte, 0, len(prefix)+len(msg)+1)
		out = append(append(append(out, prefix...), msg...), '}')
		r.broadcast(name, c, out)
	}
}

func event(t string, id uint32) []byte {
	return []byte(`{"t":"` + t + `","id":` + strconv.FormatUint(uint64(id), 10) + `}`)
}

func (r *Relay) join(name string, c *client) (peers []uint32, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rm := r.rooms[name]
	if rm == nil {
		rm = &room{clients: map[uint32]*client{}}
		r.rooms[name] = rm
	}
	if r.conns >= r.cfg.MaxConns || len(rm.clients) >= r.cfg.MaxPerRoom {
		if len(rm.clients) == 0 {
			delete(r.rooms, name)
		}
		return nil, false
	}
	rm.next++
	c.id = rm.next
	peers = make([]uint32, 0, len(rm.clients))
	for id := range rm.clients {
		peers = append(peers, id)
	}
	rm.clients[c.id] = c
	r.conns++
	return peers, true
}

func (r *Relay) leave(name string, c *client) {
	r.mu.Lock()
	rm := r.rooms[name]
	delete(rm.clients, c.id)
	r.conns--
	if len(rm.clients) == 0 {
		delete(r.rooms, name)
	}
	r.mu.Unlock()
	c.conn.Close()
	r.broadcast(name, c, event("leave", c.id))
}

// broadcast queues msg for everyone in the room but `from`. A client too slow
// to keep up misses messages rather than holding up the room.
func (r *Relay) broadcast(name string, from *client, msg []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rm := r.rooms[name]
	if rm == nil {
		return
	}
	for id, c := range rm.clients {
		if id != from.id {
			c.send(msg)
		}
	}
}

func (c *client) send(msg []byte) {
	select {
	case c.out <- msg:
	default:
	}
}

func (c *client) writer(done <-chan struct{}, pingEvery time.Duration) {
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		var err error
		select {
		case <-done:
			return
		case msg := <-c.out:
			err = c.conn.WriteText(msg)
		case <-ping.C:
			err = c.conn.Ping()
		}
		if err != nil {
			// The reader notices the closed connection and leaves the room.
			c.conn.Close()
			return
		}
	}
}
