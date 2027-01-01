// foxden-netplay is the online play server of the decomps' ports: a WebRTC
// signaling server (matchbox's protocol, internal/signal) for every game,
// a STUN server (internal/stun) for their peers to learn their public
// addresses, and TerranDomain's meeting server (internal/meet).
package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/FoxDenHome/core/netplay/internal/meet"
	"github.com/FoxDenHome/core/netplay/internal/signal"
	"github.com/FoxDenHome/core/netplay/internal/stun"
)

// meetPath is where the meeting server takes browsers' WebSockets.
const meetPath = "/terrandomain"

func main() {
	cfg := signal.Defaults()
	listen := flag.String("listen", "127.0.0.1:3536", "address for the signaling server (behind nginx)")
	stunListen := flag.String("stun", ":3478", "UDP address for the STUN server (empty: none)")
	meetListen := flag.String("meet", ":33335", "UDP address for TerranDomain's meeting server (empty: none, nor "+meetPath+")")
	games := flag.String("games", "", "GAME=mesh|star,... (empty: the built-in list)")
	flag.IntVar(&cfg.MaxConns, "max-conns", cfg.MaxConns, "connections across all rooms")
	flag.IntVar(&cfg.MaxPerIP, "max-ip", cfg.MaxPerIP, "connections from one address")
	flag.IntVar(&cfg.MaxPerRoom, "max-room", cfg.MaxPerRoom, "peers in a room")
	flag.Parse()

	if *games != "" {
		cfg.Games = map[string]signal.Topology{}
		for _, g := range strings.Split(*games, ",") {
			name, topo, ok := strings.Cut(strings.TrimSpace(g), "=")
			t, err := signal.ParseTopology(topo)
			if !ok || name == "" || strings.Contains(name, "/") || err != nil {
				log.Fatalf("-games: bad %q (want GAME=mesh or GAME=star)", g)
			}
			cfg.Games[name] = t
		}
	}

	if *stunListen != "" {
		addr, err := net.ResolveUDPAddr("udp", *stunListen)
		if err != nil {
			log.Fatalf("-stun: %v", err)
		}
		conn, err := net.ListenUDP("udp", addr)
		if err != nil {
			log.Fatalf("stun: %v", err)
		}
		log.Printf("STUN on %s", conn.LocalAddr())
		go func() { log.Fatal(stun.Serve(conn)) }()
	}

	mux := http.NewServeMux()
	mux.Handle("/", signal.New(cfg))
	if *meetListen != "" {
		addr, err := net.ResolveUDPAddr("udp", *meetListen)
		if err != nil {
			log.Fatalf("-meet: %v", err)
		}
		conn, err := net.ListenUDP("udp", addr)
		if err != nil {
			log.Fatalf("meet: %v", err)
		}
		m := meet.New(meet.Usual)
		mux.Handle(meetPath, m)
		log.Printf("TerranDomain's games on %s", conn.LocalAddr())
		go func() { log.Fatal(m.ServeUDP(conn)) }()
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("signaling on %s", *listen)
	log.Fatal(srv.ListenAndServe())
}
