package main

import (
	"log"
	"os"
	"os/signal"

	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/oauth"
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/radius"
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/util"
)

func main() {
	log.Printf("oauth-jit-radius revision %s", util.GetGitRev())

	if err := config.Load("config.yml"); err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	quitChannel := make(chan os.Signal, 1)
	signal.Notify(quitChannel, os.Interrupt)

	go radius.ListenAndServe()
	go oauth.ListenAndServe()

	<-quitChannel
	log.Println("Shutting down...")
	os.Exit(0)
}
