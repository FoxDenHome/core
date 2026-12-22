// Package signal is a WebRTC signaling server that speaks matchbox's
// protocol (https://github.com/johanhelsing/matchbox), for several games at
// once. A game is the first part of the path and a room the second:
// /<game>/<room>. Each game has its topology:
//
//   - Mesh, matchbox_server's: everyone in a room hears of everyone who comes
//     after them, and may signal anyone in it.
//   - Star, the one MegaFuse's and VacationDestination's own servers use
//     (their crates/server): the host connects to /<game>/<room>~host, the
//     clients to /<game>/<room>. The host hears of every client (and offers
//     each a connection), a client of the host only. A client that comes
//     first waits for the host; a second host is turned away; when the host
//     leaves its clients hear so and stay for a new one.
//
// The protocol, JSON over a WebSocket:
//
//	server to peer:  {"IdAssigned":ID}  {"NewPeer":ID}  {"PeerLeft":ID}
//	                 {"Signal":{"sender":ID,"data":...}}
//	peer to server:  {"Signal":{"receiver":ID,"data":...}}  "KeepAlive"
//
// IDs are UUIDs (matchbox's peers parse them as such). A query (matchbox's
// ?next=N) is ignored: one room per name.
package signal

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/FoxDenHome/core/netplay/internal/ws"
)

// Topology is how the peers of a room find each other.
type Topology int

const (
	Mesh Topology = iota
	Star
)

func (t Topology) String() string {
	if t == Star {
		return "star"
	}
	return "mesh"
}

// ParseTopology reads "mesh" or "star".
func ParseTopology(s string) (Topology, error) {
	switch s {
	case "mesh":
		return Mesh, nil
	case "star":
		return Star, nil
	}
	return 0, fmt.Errorf("unknown topology %q (mesh or star)", s)
}

// HostSuffix marks a star room's host.
const HostSuffix = "~host"

// Config is the games and the limits.
type Config struct {
	Games      map[string]Topology
	MaxConns   int // across all rooms
	MaxPerIP   int // connections from one address
	MaxPerRoom int // peers in a room
	MaxMsg     int // bytes in a message (an SDP offer is a few KB)
	Rate       float64
	Burst      float64
	IdleAfter  time.Duration // matchbox's peers send KeepAlive every 10 s
	PingEvery  time.Duration
}

// DefaultGames are the decomps' ports with online play.
func DefaultGames() map[string]Topology {
	return map[string]Topology{
		"fuse64":              Mesh, // Bomberman 64 (Fuse64): matchbox_server's rooms
		"futuretanksr":        Mesh, // Steel Reign (FutureTankSR): two players
		"mechajudgela":        Mesh, // Future Cop: L.A.P.D. (MechaJudgeLA): two players
		"megafuse":            Star, // Mega Bomberman (MegaFuse)
		"vacationdestination": Star, // Holiday Island (VacationDestination)
	}
}

// Defaults are the default games and sane limits.
func Defaults() Config {
	return Config{
		Games:      DefaultGames(),
		MaxConns:   1024,
		MaxPerIP:   32,
		MaxPerRoom: 32,
		MaxMsg:     64 << 10,
		Rate:       20,
		Burst:      200,
		IdleAfter:  60 * time.Second,
		PingEvery:  25 * time.Second,
	}
}

// Server is the signaling server, an http.Handler.
type Server struct {
	cfg Config

	mu    sync.Mutex
	rooms map[string]*room
	conns int
	perIP map[string]int
}

type room struct {
	topo  Topology
	host  *peer            // a star's middle
	peers map[string]*peer // a mesh's peers, or a star's clients
}

type peer struct {
	id   string
	conn *ws.Conn
	out  chan []byte
}

// New makes a server.
func New(cfg Config) *Server {
	return &Server{cfg: cfg, rooms: map[string]*room{}, perIP: map[string]int{}}
}

// Stats reports how many rooms and connections there are.
func (s *Server) Stats() (rooms, conns int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rooms), s.conns
}

func validRoom(r string) bool {
	if r == "" || len(r) > 128 {
		return false
	}
	for _, c := range r {
		if c <= ' ' || c > '~' || c == '/' {
			return false
		}
	}
	return true
}

// clientIP is the peer's address: nginx's X-Real-IP when the request came
// through it (from this machine), else the connection's.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
			return real
		}
	}
	return host
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	game, name, ok := strings.Cut(path, "/")
	topo, known := s.cfg.Games[game]
	if path == "" || (game != "" && !ok && known) {
		s.index(w, r)
		return
	}
	if !known {
		http.Error(w, "no such game", http.StatusNotFound)
		return
	}
	host := false
	if topo == Star {
		name, host = strings.CutSuffix(name, HostSuffix)
	}
	if !validRoom(name) {
		http.Error(w, "bad room", http.StatusBadRequest)
		return
	}
	ip := clientIP(r)
	if !s.reserve(ip) {
		http.Error(w, "too many connections", http.StatusServiceUnavailable)
		return
	}
	defer s.release(ip)
	conn, err := ws.Upgrade(w, r, s.cfg.MaxMsg)
	if err != nil {
		return
	}
	p := &peer{id: uuid(), conn: conn, out: make(chan []byte, 256)}
	// matchbox's server, too, gives every peer its id first, even one it
	// then turns away.
	if err := conn.WriteText(event("IdAssigned", p.id)); err != nil {
		conn.Close()
		return
	}
	done := make(chan struct{})
	defer close(done)
	go p.writer(done, s.cfg.PingEvery)

	key := game + "/" + name
	if why := s.enter(key, topo, p, host); why != "" {
		log.Printf("%s %s: %s", ip, key, why)
		conn.CloseWith(1008) // policy violation
		return
	}
	defer s.leave(key, p, host)

	tokens := s.cfg.Burst
	last := time.Now()
	for {
		_ = conn.SetReadDeadline(time.Now().Add(s.cfg.IdleAfter))
		op, msg, err := conn.Read()
		if err != nil {
			return
		}
		now := time.Now()
		tokens = min(s.cfg.Burst, tokens+now.Sub(last).Seconds()*s.cfg.Rate)
		last = now
		if tokens < 1 {
			conn.CloseWith(1008)
			return
		}
		tokens--
		if op != ws.OpText {
			continue
		}
		var req struct {
			Signal *struct {
				Receiver string          `json:"receiver"`
				Data     json.RawMessage `json:"data"`
			}
		}
		if msg = bytes.TrimSpace(msg); len(msg) == 0 || msg[0] != '{' {
			continue // "KeepAlive", or nothing we know
		}
		if json.Unmarshal(msg, &req) != nil || req.Signal == nil || len(req.Signal.Data) == 0 {
			continue
		}
		s.signal(key, p, host, req.Signal.Receiver, req.Signal.Data)
	}
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	games := make([]string, 0, len(s.cfg.Games))
	for g, t := range s.cfg.Games {
		games = append(games, fmt.Sprintf("  /%s/ROOM  (%s)\n", g, t))
	}
	sort.Strings(games)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "A WebRTC signaling server (matchbox's protocol) for these games' online play, as wss://%s/GAME:\n\n%s\nSTUN: stun:%s:3478\n",
		r.Host, strings.Join(games, ""), r.Host)
}

func (s *Server) reserve(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns >= s.cfg.MaxConns || s.perIP[ip] >= s.cfg.MaxPerIP {
		return false
	}
	s.conns++
	s.perIP[ip]++
	return true
}

func (s *Server) release(ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns--
	if s.perIP[ip]--; s.perIP[ip] <= 0 {
		delete(s.perIP, ip)
	}
}

// enter puts p in the room, or says why not.
func (s *Server) enter(key string, topo Topology, p *peer, host bool) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	rm := s.rooms[key]
	if rm == nil {
		rm = &room{topo: topo, peers: map[string]*peer{}}
		s.rooms[key] = rm
	}
	n := len(rm.peers)
	if rm.host != nil {
		n++
	}
	switch {
	case n >= s.cfg.MaxPerRoom:
		return "room full"
	case host && rm.host != nil:
		return "room has a host already"
	}
	switch {
	case topo == Mesh:
		for _, o := range rm.peers {
			o.send(event("NewPeer", p.id))
		}
		rm.peers[p.id] = p
	case host:
		// The clients that waited: the host offers each a connection.
		for id := range rm.peers {
			p.send(event("NewPeer", id))
		}
		rm.host = p
	default:
		if rm.host != nil {
			rm.host.send(event("NewPeer", p.id))
		}
		rm.peers[p.id] = p
	}
	return ""
}

func (s *Server) leave(key string, p *peer, host bool) {
	p.conn.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	rm := s.rooms[key]
	if rm == nil {
		return
	}
	left := event("PeerLeft", p.id)
	switch {
	case host:
		if rm.host == p {
			rm.host = nil
			for _, c := range rm.peers {
				c.send(left)
			}
		}
	case rm.peers[p.id] == p:
		delete(rm.peers, p.id)
		if rm.topo == Mesh {
			for _, o := range rm.peers {
				o.send(left)
			}
		} else if rm.host != nil {
			rm.host.send(left)
		}
	}
	if rm.host == nil && len(rm.peers) == 0 {
		delete(s.rooms, key)
	}
}

// signal passes an offer, an answer or a candidate on: in a mesh to anyone
// in the room, in a star only between the host and a client.
func (s *Server) signal(key string, from *peer, host bool, to string, data json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rm := s.rooms[key]
	if rm == nil {
		return
	}
	var dst *peer
	switch {
	case rm.topo == Mesh || host:
		dst = rm.peers[to]
	case rm.host != nil && rm.host.id == to:
		dst = rm.host
	}
	if dst == nil || dst == from {
		return
	}
	msg, _ := json.Marshal(map[string]any{"Signal": map[string]any{"sender": from.id, "data": data}})
	dst.send(msg)
}

func event(kind, id string) []byte {
	b, _ := json.Marshal(map[string]string{kind: id})
	return b
}

func uuid() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// send queues msg. A peer too slow to keep up is dropped: a lost offer or
// candidate would leave its connection hanging anyway.
func (p *peer) send(msg []byte) {
	select {
	case p.out <- msg:
	default:
		go p.conn.CloseWith(1008)
	}
}

func (p *peer) writer(done <-chan struct{}, pingEvery time.Duration) {
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		var err error
		select {
		case <-done:
			return
		case msg := <-p.out:
			err = p.conn.WriteText(msg)
		case <-ping.C:
			err = p.conn.Ping()
		}
		if err != nil {
			// The reader notices the closed connection and leaves the room.
			p.conn.Close()
			return
		}
	}
}
