package udp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"sync/atomic"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
)

type Listener struct {
	addr    *net.UDPAddr
	udpConn *net.UDPConn
	proto   config.BackendProtocol

	listenCtx    context.Context
	listenCancel context.CancelFunc
	startOnce    sync.Once
	running      atomic.Bool

	connLock sync.Mutex
	conns    map[connectionKey]*Conn
}

var _ conn.Listener = &Listener{}

func (l *Listener) Start() {
	l.startOnce.Do(func() {
		l.running.Store(true)
		go l.reader()
	})

	<-l.listenCtx.Done()
}

func NewListener(addr string, proto config.BackendProtocol) (*Listener, error) {
	if proto != config.PROTO_QUIC {
		return nil, errors.New("UDP listener only supports QUIC")
	}

	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}

	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return nil, err
	}

	// Use the bound address rather than the requested one, so that a
	// wildcard or ephemeral port resolves to what we are actually
	// listening on. This address is reported by Addr, used as the
	// listener label on metrics, and sent as the PROXY protocol
	// destination.
	boundAddr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("unexpected UDP local address type %T", conn.LocalAddr())
	}

	l := &Listener{
		addr:    boundAddr,
		proto:   proto,
		udpConn: conn,
		conns:   make(map[connectionKey]*Conn),
	}
	l.listenCtx, l.listenCancel = context.WithCancel(context.Background())
	return l, nil
}

func (l *Listener) removeConn(connObj *Conn) {
	connKey := makeConnKey(connObj.remoteAddr)

	l.connLock.Lock()
	defer l.connLock.Unlock()
	if l.conns[connKey] == connObj {
		delete(l.conns, connKey)
	}
}

func (l *Listener) handlePacket(buf []byte, addr *net.UDPAddr) {
	connKey := makeConnKey(addr)

	l.connLock.Lock()
	connObj, ok := l.conns[connKey]
	if !ok || !connObj.open.Load() {
		connObj = &Conn{
			remoteAddr: addr,
			listener:   l,
		}
		connObj.init()
		l.conns[connKey] = connObj
		conn.RawConnectionsTotal.WithLabelValues(l.proto.String(), l.IPProto(), l.addr.String()).Inc()
	}
	l.connLock.Unlock()

	connObj.handlePacket(buf)
}

func (l *Listener) reader() {
	buf := make([]byte, 65535)
	for l.running.Load() {
		n, addr, err := l.udpConn.ReadFromUDP(buf)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				log.Printf("Error reading from UDP: %v", err)
			}
			_ = l.Close()
			return
		}

		// The datagram is handed off to the connection's goroutine
		// through a channel, while buf is reused by the next read, so
		// it has to be copied rather than aliased.
		pkt := make([]byte, n)
		copy(pkt, buf[:n])

		l.handlePacket(pkt, addr)
	}
}

func (l *Listener) Addr() net.Addr {
	return l.addr
}

func (l *Listener) Close() error {
	l.connLock.Lock()
	l.running.Store(false)
	conns := make([]*Conn, 0, len(l.conns))
	for _, connObj := range l.conns {
		conns = append(conns, connObj)
	}
	clear(l.conns)
	l.connLock.Unlock()

	// Closed outside connLock: closeConn takes only the connection's own
	// lock, and the entries are already gone from the map.
	for _, connObj := range conns {
		_ = connObj.closeConn()
	}

	l.listenCancel()
	return l.udpConn.Close()
}

func (l *Listener) IPProto() string {
	return "UDP"
}
