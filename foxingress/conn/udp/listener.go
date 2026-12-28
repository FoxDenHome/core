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
	"github.com/FoxDenHome/core/foxingress/internal/handoff"
)

type Listener struct {
	// configAddr is the address as configured, addr the one it is bound to
	configAddr string

	addr    *net.UDPAddr
	udpConn *net.UDPConn
	proto   config.BackendProtocol

	listenCtx    context.Context
	listenCancel context.CancelFunc
	startOnce    sync.Once
	running      atomic.Bool

	// stopCtx is cancelled for a handoff
	stopCtx context.Context
	stop    context.CancelFunc

	// readLock is held while reading packets
	readLock sync.Mutex

	connLock sync.Mutex
	conns    map[connectionKey]*Conn
}

var _ conn.Listener = &Listener{}

func (l *Listener) Start() {
	l.startOnce.Do(func() {
		l.connLock.Lock()
		for _, connObj := range l.conns {
			connObj.start()
		}
		l.connLock.Unlock()

		l.running.Store(true)
		go l.reader()
	})

	<-l.listenCtx.Done()
}

func NewListener(addr string, proto config.BackendProtocol, inherited *handoff.Listener) (*Listener, error) {
	if proto != config.PROTO_QUIC {
		return nil, errors.New("UDP listener only supports QUIC")
	}

	conn := inheritSocket(addr, inherited)
	if conn == nil {
		// Its flows answer from the old socket, so they end with it. It may
		// also overlap with the new one.
		inherited.Close()
		inherited = nil

		udpAddr, err := net.ResolveUDPAddr("udp", addr)
		if err != nil {
			return nil, err
		}
		conn, err = net.ListenUDP("udp", udpAddr)
		if err != nil {
			return nil, err
		}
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
		configAddr: addr,
		addr:       boundAddr,
		proto:      proto,
		udpConn:    conn,
		conns:      make(map[connectionKey]*Conn),
	}
	l.listenCtx, l.listenCancel = context.WithCancel(context.Background())
	l.stopCtx, l.stop = context.WithCancel(context.Background())
	if inherited != nil {
		for _, flow := range inherited.Flows {
			l.inheritFlow(flow)
		}
	}
	return l, nil
}

// inheritSocket returns the previous process's socket, or nil if it can't be
// used for addr.
func inheritSocket(addr string, inherited *handoff.Listener) *net.UDPConn {
	if inherited == nil || inherited.Addr != addr {
		return nil
	}
	packetConn, err := inherited.Socket.PacketConn()
	if err != nil {
		log.Printf("Could not take over the listener on %s: %v", addr, err)
		return nil
	}
	udpConn, ok := packetConn.(*net.UDPConn)
	if !ok {
		_ = packetConn.Close()
		return nil
	}
	return udpConn
}

// inheritFlow adds a flow from the previous process, which Start continues.
func (l *Listener) inheritFlow(flow *handoff.UDPFlow) {
	connObj := &Conn{
		remoteAddr: net.UDPAddrFromAddrPort(flow.Client),
		listener:   l,
	}
	if flow.Backend != nil {
		beConn, err := flow.Backend.Socket.Conn()
		if err != nil {
			log.Printf("Could not take over a connection to %s: %v", flow.Backend.Info.String(), err)
			return
		}
		udpConn, ok := beConn.(*net.UDPConn)
		if !ok {
			_ = beConn.Close()
			return
		}
		connObj.beConn = udpConn
		connObj.backend = &flow.Backend.Info
		connObj.beConnCounted.Store(flow.Answered)
	}
	connObj.init()
	for _, pkt := range flow.Packets {
		select {
		case connObj.inPackets <- pkt:
		default:
		}
	}
	l.conns[makeConnKey(connObj.remoteAddr)] = connObj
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
		connObj.start()
		l.conns[connKey] = connObj
		conn.RawConnectionsTotal.WithLabelValues(l.proto.String(), l.IPProto(), l.addr.String()).Inc()
	}
	l.connLock.Unlock()

	connObj.handlePacket(buf)
}

func (l *Listener) reader() {
	l.readLock.Lock()
	defer l.readLock.Unlock()

	buf := make([]byte, 65535)
	for l.running.Load() && l.stopCtx.Err() == nil {
		n, addr, err := l.udpConn.ReadFromUDP(buf)
		if err != nil {
			if l.stopCtx.Err() != nil {
				return
			}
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

func (l *Listener) Handoff() (*handoff.Listener, error) {
	l.stop()
	_ = l.udpConn.SetReadDeadline(conn.Interrupted)

	// Once the reader has returned, there are no new flows
	l.readLock.Lock()
	defer l.readLock.Unlock()

	l.connLock.Lock()
	conns := make([]*Conn, 0, len(l.conns))
	for _, connObj := range l.conns {
		conns = append(conns, connObj)
	}
	clear(l.conns)
	l.connLock.Unlock()

	state := &handoff.Listener{Proto: l.proto, Addr: l.configAddr}
	for _, connObj := range conns {
		if flow := connObj.handOff(); flow != nil {
			state.Flows = append(state.Flows, flow)
		}
	}

	var err error
	state.Socket, err = handoff.NewSocket(l.udpConn)
	if err != nil {
		state.Close()
		return nil, err
	}
	return state, l.Close()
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
