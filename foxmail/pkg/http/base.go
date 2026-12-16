package http

import (
	"log"
	"net/http"

	"github.com/FoxDenHome/core/foxmail/pkg/config"
)

func ListenAndServe() {
	httpCfg := config.Get().Http
	if httpCfg.Listener == "" {
		return
	}

	log.Printf("HTTP listener on %s", httpCfg.Listener)

	err := http.ListenAndServe(httpCfg.Listener, nil)
	if err != nil {
		log.Fatalf("Error serving HTTP listener: %v", err)
	}
}
