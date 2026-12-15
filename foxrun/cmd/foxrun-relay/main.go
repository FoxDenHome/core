// foxrun-relay passes fox.run multiplayer messages between the players in a
// room. See internal/relay.
package main

import (
	"flag"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxrun/internal/relay"
)

func main() {
	cfg := relay.Defaults()
	listen := flag.String("listen", "127.0.0.1:8090", "address to listen on (behind the website's nginx)")
	origins := flag.String("origins", "", "comma-separated hosts pages may connect from (empty: any)")
	static := flag.String("static", "", "also serve this directory (the built site), to try the game locally")
	flag.IntVar(&cfg.MaxConns, "max-conns", cfg.MaxConns, "connections across all rooms")
	flag.IntVar(&cfg.MaxPerRoom, "max-room", cfg.MaxPerRoom, "players in a room")
	flag.Parse()
	for _, o := range strings.Split(*origins, ",") {
		if o = strings.TrimSpace(o); o != "" {
			cfg.Origins = append(cfg.Origins, o)
		}
	}

	var handler http.Handler = relay.New(cfg).Handler()
	if *static != "" {
		mux := http.NewServeMux()
		mux.Handle("/relay/", handler)
		mux.Handle("/", http.FileServer(http.Dir(*static)))
		handler = mux
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("foxrun-relay listening on %s", *listen)
	log.Fatal(srv.ListenAndServe())
}
