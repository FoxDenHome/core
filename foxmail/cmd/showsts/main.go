package main

import (
	"log"
	"os"
	"time"

	"github.com/FoxDenHome/core/foxmail/pkg/config"
	"github.com/FoxDenHome/core/foxmail/pkg/mail/mtasts"
)

func main() {
	config.Get().Sender.MtaSts.Enable = true

	domain := os.Args[1]
	policy, err := mtasts.GetPolicy(domain)
	if err != nil {
		panic(err)
	}
	log.Printf("Stuff A: %v", policy)

	policy, err = mtasts.GetPolicy(domain)
	if err != nil {
		panic(err)
	}
	log.Printf("Stuff B: %v", policy)

	time.Sleep(time.Second * 5)
}
