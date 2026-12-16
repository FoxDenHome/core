package main

import (
	"log"

	"github.com/FoxDenHome/core/foxmail/pkg/config"
	"github.com/FoxDenHome/core/foxmail/pkg/http"
	"github.com/FoxDenHome/core/foxmail/pkg/receiver/smtp"
	"github.com/FoxDenHome/core/foxmail/pkg/util"
)

func main() {
	log.Printf("foxMail git revision %s", util.GetGitRevision())

	go http.ListenAndServe()

	err := smtp.New(&config.Get().Receiver.Smtp).ListenAndServe()
	if err != nil {
		panic(err)
	}
}
