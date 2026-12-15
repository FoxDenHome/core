// foxden-netplay is the online play server of the decomps' ports: a WebRTC
// signaling server (matchbox's protocol, internal/signal) for every game,
// and a STUN server (internal/stun) for their peers to learn their public
// addresses.
package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/FoxDenHome/core/netplay/internal/signal"
	"github.com/FoxDenHome/core/netplay/internal/stun"
)

func main() {
	cfg := signal.Defaults()
	listen := flag.String("listen", "127.0.0.1:3536", "address for the signaling server (behind nginx)")
	stunListen := flag.String("stun", ":3478", "UDP address for the STUN server (empty: none)")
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

	srv := &http.Server{
		Addr:              *listen,
		Handler:           signal.New(cfg),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("signaling on %s", *listen)
	log.Fatal(srv.ListenAndServe())
}
