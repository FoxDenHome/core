package main

import (
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
	"github.com/FoxDenHome/core/foxingress/conn/reg"
	"github.com/FoxDenHome/core/foxingress/internal/handoff"
	"github.com/FoxDenHome/core/foxingress/util"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// handoffTimeout is far more than a handoff takes. If one hangs, we still have
// to exit for the next process to start.
const handoffTimeout = 10 * time.Second

func listen(host string, proto config.BackendProtocol, inherited *handoff.Listener) conn.Listener {
	if host == "" {
		log.Printf("%s listener is disabled", proto.String())
		inherited.Close()
		return nil
	}

	if inherited != nil {
		log.Printf("Taking over %d %s connection(s)", len(inherited.Conns)+len(inherited.Flows), proto.String())
	}
	listener, err := reg.GetListenerForProto(host, proto, inherited)
	if err != nil {
		log.Fatalf("%s server could not listen on %s: %v", proto.String(), host, err)
	}
	log.Printf("%s listener started on %s", proto.String(), host)
	return listener
}

func promListen() net.Listener {
	promAddr := config.GetPrometheusAddr()
	if promAddr == "" {
		return nil
	}

	ln, err := net.Listen("tcp", promAddr)
	if err != nil {
		log.Fatalf("Error starting Prometheus listener: %v", err)
	}
	log.Printf("Prometheus listener started on %s", promAddr)
	return ln
}

// handOff passes everything open to the next process, by way of systemd.
func handOff(listeners []conn.Listener) {
	time.AfterFunc(handoffTimeout, func() {
		log.Fatalf("Handoff timed out")
	})

	state := &handoff.State{}
	connections := 0
	for _, listener := range listeners {
		l, err := listener.Handoff()
		if err != nil {
			log.Printf("Could not hand off the listener on %s: %v", listener.Addr(), err)
			continue
		}
		state.Listeners = append(state.Listeners, l)
		connections += len(l.Conns) + len(l.Flows)
	}

	if err := handoff.Store(state); err != nil {
		log.Fatalf("Could not hand off %d connection(s): %v", connections, err)
	}
	log.Printf("Handed off %d connection(s)", connections)
}

func main() {
	log.Printf("foxIngress git revision %s", util.GetGitRevision())

	// Before taking over anything, so that a restart right now passes it on
	terminate := make(chan os.Signal, 1)
	if handoff.Available() {
		signal.Notify(terminate, syscall.SIGTERM)
	}

	config.Load()

	inherited, err := handoff.Receive()
	if err != nil {
		log.Printf("Could not take over the previous process's connections: %v", err)
	}

	var listeners []conn.Listener
	for _, l := range []struct {
		proto config.BackendProtocol
		addr  string
	}{
		{config.PROTO_HTTP, config.GetHTTPAddr()},
		{config.PROTO_HTTPS, config.GetHTTPSAddr()},
		{config.PROTO_QUIC, config.GetQUICAddr()},
	} {
		if listener := listen(l.addr, l.proto, inherited.Take(l.proto)); listener != nil {
			listeners = append(listeners, listener)
		}
	}
	inherited.Close()
	prom := promListen()

	util.DropPrivs()

	ended := make(chan conn.Listener, len(listeners))
	for _, listener := range listeners {
		go func() {
			listener.Start()
			ended <- listener
		}()
	}
	if prom != nil {
		go func() {
			err := http.Serve(prom, promhttp.Handler())
			log.Fatalf("Error serving Prometheus listener: %v", err)
		}()
	}

	if err := handoff.Ready(); err != nil {
		log.Printf("Could not notify the service manager: %v", err)
	}

	select {
	case listener := <-ended:
		log.Fatalf("Listener on %s ended unexpectedly", listener.Addr())
	case <-terminate:
		handOff(listeners)
	}
}
