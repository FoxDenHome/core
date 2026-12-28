package tcp

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
	"github.com/FoxDenHome/core/foxingress/conn/tcp/vhost"
	"github.com/FoxDenHome/core/foxingress/internal/handoff"
	"github.com/FoxDenHome/core/foxingress/util/proxy"
)

const backendDialTimeout = 10 * time.Second

// handleConnection routes and proxies a client that has already sent header. If
// a handoff interrupts that, it returns the connection's state.
func (l *Listener) handleConnection(client net.Conn, header []byte) *handoff.TCPConn {
	defer func() {
		_ = client.Close()
	}()

	// Clients that never finish sending their first request or ClientHello
	// would otherwise hold a goroutine and socket forever
	_ = client.SetReadDeadline(time.Now().Add(l.headerTimeout))
	defer l.interruptible(client)()

	sniffed := client
	if len(header) > 0 {
		sniffed = &prefixConn{Conn: client, reader: io.MultiReader(bytes.NewReader(header), client)}
	}

	var clientInfo vhost.Info
	var err error
	switch l.proto {
	case config.PROTO_HTTP:
		clientInfo, err = vhost.HTTP(sniffed)
	case config.PROTO_HTTPS:
		clientInfo, err = vhost.TLS(sniffed)
	default:
		log.Fatalf("Invalid TCP protocol %s", l.proto.String())
		return nil
	}
	if err != nil {
		if l.stopCtx.Err() != nil {
			// Whatever the error was, the next process runs into it as well,
			// unless it was the interruption
			return handOffNegotiation(client, clientInfo.HeaderData())
		}
		if config.Verbose {
			log.Printf("Error decoding protocol from %v: %v", client.RemoteAddr(), err)
		}
		return nil
	}
	l.clearReadDeadline(client)

	hostname := strings.ToLower(clientInfo.Host())

	backend, err := config.GetBackend(hostname, l.proto)
	if err != nil {
		log.Printf("Couldn't get backend for %s: %v", hostname, err)
		return nil
	}

	if backend == nil {
		// This means we don't want to handle the connection
		return nil
	}

	useHost := backend.Host
	if backend.HostPassthrough {
		useHost = hostname
	}

	ipport := fmt.Sprintf("[%s]:%d", useHost, backend.Port)
	dialer := net.Dialer{Timeout: backendDialTimeout}
	backendConn, err := dialer.DialContext(l.stopCtx, "tcp", ipport)
	if err != nil {
		if l.stopCtx.Err() != nil {
			return handOffNegotiation(client, clientInfo.HeaderData())
		}
		conn.ConnectionErrorsTotal.WithLabelValues(l.proto.String(), l.IPProto(), l.listener.Addr().String(), backend.Match, backend.String()).Inc()
		log.Printf("Couldn't dial backend connection to %s: %v", backend.String(), err)
		return nil
	}

	conn.ConnectionsTotal.WithLabelValues(l.proto.String(), l.IPProto(), l.listener.Addr().String(), backend.Match, backend.String()).Inc()

	// Send the PROXY header and the sniffed data in a single write, so they
	// leave in one segment rather than as a tiny packet followed by the rest
	var initialData []byte
	if backend.ProxyProtocol {
		initialData, err = proxy.ConnPayload(client)
		if err != nil {
			_ = backendConn.Close()
			log.Printf("Could not build PROXY protocol payload for %s: %v", backend.String(), err)
			return nil
		}
	}
	initialData = append(initialData, clientInfo.HeaderData()...)

	return l.proxyConnection(client, backendConn, backend, handoff.Half{Pending: initialData}, handoff.Half{})
}

func handOffNegotiation(client net.Conn, header []byte) *handoff.TCPConn {
	socket, err := handoff.NewSocket(client)
	if err != nil {
		log.Printf("Could not hand off the connection from %v: %v", client.RemoteAddr(), err)
		return nil
	}
	return &handoff.TCPConn{Client: socket, Header: header}
}

// resumeConnection continues a connection from the previous process.
func (l *Listener) resumeConnection(state *handoff.TCPConn) *handoff.TCPConn {
	client, err := state.Client.Conn()
	if err != nil {
		log.Printf("Could not take over a client connection: %v", err)
		if state.Backend != nil {
			state.Backend.Socket.Close()
		}
		return nil
	}

	if state.Backend == nil {
		return l.handleConnection(client, state.Header)
	}

	defer func() {
		_ = client.Close()
	}()
	backendConn, err := state.Backend.Socket.Conn()
	if err != nil {
		log.Printf("Could not take over a connection to %s: %v", state.Backend.Info.String(), err)
		return nil
	}
	defer l.interruptible(client)()
	return l.proxyConnection(client, backendConn, &state.Backend.Info, state.Up, state.Down)
}

// proxyConnection copies between the client and the backend until both are
// done, and closes backendConn. If a handoff interrupts it, it returns the
// connection's state.
func (l *Listener) proxyConnection(client net.Conn, backendConn net.Conn, backend *config.BackendInfo, up handoff.Half, down handoff.Half) *handoff.TCPConn {
	open := conn.OpenConnections.WithLabelValues(l.proto.String(), l.IPProto(), l.listener.Addr().String(), backend.Match, backend.String())
	open.Inc()
	defer open.Dec()
	defer func() {
		_ = backendConn.Close()
	}()
	defer l.interruptible(backendConn)()

	if !joinConnections(client, backendConn, &up, &down) {
		return nil
	}

	clientSocket, err := handoff.NewSocket(client)
	if err == nil {
		var backendSocket handoff.Socket
		backendSocket, err = handoff.NewSocket(backendConn)
		if err == nil {
			return &handoff.TCPConn{
				Client:  clientSocket,
				Backend: &handoff.Backend{Socket: backendSocket, Info: *backend},
				Up:      up,
				Down:    down,
			}
		}
		clientSocket.Close()
	}
	log.Printf("Could not hand off a connection to %s: %v", backend.String(), err)
	return nil
}

type closeWriter interface {
	CloseWrite() error
}

// halfJoin copies one direction, continuing at half. It returns false if the
// connection is over in both directions.
func halfJoin(dst net.Conn, src net.Conn, half *handoff.Half) bool {
	if half.Done {
		return true
	}

	var err error
	if len(half.Pending) > 0 {
		var n int
		n, err = dst.Write(half.Pending)
		half.Pending = half.Pending[n:]
	}
	if err == nil {
		half.Pending, err = copyConn(dst, src)
	}

	if err == nil {
		// src sent FIN: pass it on, but keep the other direction running so
		// a peer that half-closes still gets its response
		if cw, ok := dst.(closeWriter); ok && cw.CloseWrite() == nil {
			half.Done = true
			return true
		}
	} else if errors.Is(err, os.ErrDeadlineExceeded) {
		// Nothing but a handoff sets deadlines at this point
		return true
	} else if !errors.Is(err, net.ErrClosed) && config.Verbose {
		log.Printf("Proxy copy from %v to %v failed with error %v", src.RemoteAddr(), dst.RemoteAddr(), err)
	}

	// Tear down both directions, unblocking the other halfJoin
	_ = dst.Close()
	_ = src.Close()
	return false
}

// joinConnections copies in both directions until the connection is over. If it
// returns true, a deadline interrupted that, and up and down are where to
// continue.
func joinConnections(client net.Conn, backend net.Conn, up *handoff.Half, down *handoff.Half) bool {
	var wg sync.WaitGroup
	var closed atomic.Bool
	wg.Go(func() {
		if !halfJoin(backend, client, up) {
			closed.Store(true)
		}
	})
	wg.Go(func() {
		if !halfJoin(client, backend, down) {
			closed.Store(true)
		}
	})
	wg.Wait()
	return !closed.Load() && (!up.Done || !down.Done)
}
