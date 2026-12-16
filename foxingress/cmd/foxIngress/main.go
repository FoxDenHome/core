package main

import (
	"log"
	"net"
	"net/http"
	"sync"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn/reg"
	"github.com/FoxDenHome/core/foxingress/util"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var initWait sync.WaitGroup
var listenerClosedWait sync.WaitGroup
var privilegeDropWait sync.WaitGroup

func doProxy(host string, proto config.BackendProtocol) {
	if host == "" {
		log.Printf("%s listener is disabled", proto.String())
		initWait.Done()
		listenerClosedWait.Done()
		return
	}

	defer func() {
		listenerClosedWait.Done()
		log.Fatalf("listener goroutine ended unexpectedly")
	}()

	listener, err := reg.GetListenerForProto(host, proto)

	initWait.Done()
	if err != nil {
		log.Fatalf("%s server could not listen on %s: %v", proto.String(), host, err)
		return
	}

	log.Printf("%s listener started on %s", proto.String(), host)
	privilegeDropWait.Wait()

	log.Printf("%s listener enabled on %s", proto.String(), host)
	listener.Start()
}

func promListen() {
	promAddr := config.GetPrometheusAddr()
	if promAddr == "" {
		initWait.Done()
		listenerClosedWait.Done()
		return
	}

	ln, err := net.Listen("tcp", promAddr)
	if err != nil {
		log.Fatalf("Error starting Prometheus listener: %v", err)
	}

	log.Printf("Prometheus listener started on %s", promAddr)

	initWait.Done()
	privilegeDropWait.Wait()

	go func() {
		defer listenerClosedWait.Done()

		err := http.Serve(ln, promhttp.Handler())
		if err != nil {
			log.Fatalf("Error serving Prometheus listener: %v", err)
		}
	}()

	log.Printf("Prometheus listener enabled on %s", promAddr)
}

func main() {
	log.Printf("foxIngress git revision %s", util.GetGitRevision())

	config.Load()

	privilegeDropWait.Add(1)

	initWait.Add(4)
	listenerClosedWait.Add(4)
	go promListen()
	go doProxy(config.GetHTTPAddr(), config.PROTO_HTTP)
	go doProxy(config.GetHTTPSAddr(), config.PROTO_HTTPS)
	go doProxy(config.GetQUICAddr(), config.PROTO_QUIC)

	initWait.Wait()
	util.DropPrivs()
	privilegeDropWait.Done()

	listenerClosedWait.Wait()
}
