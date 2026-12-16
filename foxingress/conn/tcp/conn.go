package tcp

import (
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
	"github.com/FoxDenHome/core/foxingress/conn/tcp/vhost"
	"github.com/FoxDenHome/core/foxingress/util/proxy"
)

func (l *Listener) handleConnection(client net.Conn) {
	conn.RawConnectionsTotal.WithLabelValues(l.proto.String(), l.IPProto(), l.listener.Addr().String()).Inc()

	defer func() {
		_ = client.Close()
	}()

	// Clients that never finish sending their first request or ClientHello
	// would otherwise hold a goroutine and socket forever
	_ = client.SetReadDeadline(time.Now().Add(l.headerTimeout))

	var clientInfo vhost.Info
	var err error
	switch l.proto {
	case config.PROTO_HTTP:
		clientInfo, err = vhost.HTTP(client)
	case config.PROTO_HTTPS:
		clientInfo, err = vhost.TLS(client)
	default:
		log.Fatalf("Invalid TCP protocol %s", l.proto.String())
		return
	}
	if err != nil {
		if config.Verbose {
			log.Printf("Error decoding protocol from %v: %v", client.RemoteAddr(), err)
		}
		return
	}
	_ = client.SetReadDeadline(time.Time{})

	hostname := strings.ToLower(clientInfo.Host())

	backend, err := config.GetBackend(hostname, l.proto)
	if err != nil {
		log.Printf("Couldn't get backend for %s: %v", hostname, err)
		return
	}

	if backend == nil {
		// This means we don't want to handle the connection
		return
	}

	useHost := backend.Host
	if backend.HostPassthrough {
		useHost = hostname
	}

	ipport := fmt.Sprintf("[%s]:%d", useHost, backend.Port)
	backendConn, err := net.DialTimeout("tcp", ipport, time.Duration(10000)*time.Millisecond)
	if err != nil {
		conn.ConnectionErrorsTotal.WithLabelValues(l.proto.String(), l.IPProto(), l.listener.Addr().String(), backend.Match, backend.String()).Inc()
		log.Printf("Couldn't dial backend connection to %s: %v", backend.String(), err)
		return
	}

	conn.OpenConnections.WithLabelValues(l.proto.String(), l.IPProto(), l.listener.Addr().String(), backend.Match, backend.String()).Inc()
	conn.ConnectionsTotal.WithLabelValues(l.proto.String(), l.IPProto(), l.listener.Addr().String(), backend.Match, backend.String()).Inc()
	defer func() {
		_ = backendConn.Close()
		conn.OpenConnections.WithLabelValues(l.proto.String(), l.IPProto(), l.listener.Addr().String(), backend.Match, backend.String()).Dec()
	}()

	// Send the PROXY header and the sniffed data in a single writev, so they
	// leave in one segment rather than as a tiny packet followed by the rest
	initialData := make(net.Buffers, 0, 2)
	if backend.ProxyProtocol {
		proxyPayload, err := proxy.ConnPayload(client)
		if err != nil {
			log.Printf("Could not build PROXY protocol payload for %s: %v", backend.String(), err)
			return
		}
		initialData = append(initialData, proxyPayload)
	}
	initialData = append(initialData, clientInfo.HeaderData())

	_, err = initialData.WriteTo(backendConn)
	if err != nil {
		log.Printf("Error copying header from client to backend for %s: %v", backend.String(), err)
		return
	}

	joinConnections(client, backendConn)
}

type closeWriter interface {
	CloseWrite() error
}

func halfJoin(wg *sync.WaitGroup, dst net.Conn, src net.Conn) {
	defer wg.Done()

	_, err := copyConn(dst, src)
	if err == nil {
		// src sent FIN: pass it on, but keep the other direction running so
		// a peer that half-closes still gets its response
		if cw, ok := dst.(closeWriter); ok && cw.CloseWrite() == nil {
			return
		}
	} else if !errors.Is(err, net.ErrClosed) && config.Verbose {
		log.Printf("Proxy copy from %v to %v failed with error %v", src.RemoteAddr(), dst.RemoteAddr(), err)
	}

	// Tear down both directions, unblocking the other halfJoin
	_ = dst.Close()
	_ = src.Close()
}

func joinConnections(c1 net.Conn, c2 net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go halfJoin(&wg, c1, c2)
	go halfJoin(&wg, c2, c1)
	wg.Wait()
}
