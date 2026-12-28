package tcp

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"sync"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
	"github.com/FoxDenHome/core/foxingress/internal/handoff"
)

// clientHeaderTimeout bounds how long a client may take to send the data we
// sniff the hostname from
const clientHeaderTimeout = 10 * time.Second

type Listener struct {
	listener      *net.TCPListener
	addr          string
	proto         config.BackendProtocol
	headerTimeout time.Duration

	// stopCtx is cancelled for a handoff
	stopCtx context.Context
	stop    context.CancelFunc

	// acceptLock is held while accepting connections
	acceptLock sync.Mutex
	handlers   sync.WaitGroup

	// inherited are connections from the previous process, continued by Start
	inherited []*handoff.TCPConn

	handedOffLock sync.Mutex
	handedOff     []*handoff.TCPConn
}

var _ conn.Listener = &Listener{}

func NewListener(addr string, proto config.BackendProtocol, inherited *handoff.Listener) (*Listener, error) {
	if proto == config.PROTO_QUIC {
		return nil, errors.New("TCP listener does not support QUIC")
	}

	listener, err := listen(addr, inherited)
	if err != nil {
		return nil, err
	}

	l := &Listener{
		listener:      listener,
		addr:          addr,
		proto:         proto,
		headerTimeout: clientHeaderTimeout,
	}
	l.stopCtx, l.stop = context.WithCancel(context.Background())
	if inherited != nil {
		l.inherited = inherited.Conns
	}
	return l, nil
}

func listen(addr string, inherited *handoff.Listener) (*net.TCPListener, error) {
	var listener net.Listener
	var err error
	if inherited != nil {
		if inherited.Addr == addr {
			listener, err = inherited.Socket.Listener()
			if err != nil {
				log.Printf("Could not take over the listener on %s: %v", addr, err)
				listener = nil
			}
		}
		// The new one may overlap with it
		inherited.Socket.Close()
	}

	if listener == nil {
		listenConfig := net.ListenConfig{Control: listenControl}
		listener, err = listenConfig.Listen(context.Background(), "tcp", addr)
		if err != nil {
			return nil, err
		}
	}

	tcpListener, ok := listener.(*net.TCPListener)
	if !ok {
		_ = listener.Close()
		return nil, errors.New("not a TCP listener")
	}
	return tcpListener, nil
}

func (l *Listener) Start() {
	l.acceptLock.Lock()
	defer l.acceptLock.Unlock()

	for _, state := range l.inherited {
		l.handle(func() *handoff.TCPConn {
			return l.resumeConnection(state)
		})
	}
	l.inherited = nil

	for l.stopCtx.Err() == nil {
		connection, err := l.listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) && l.stopCtx.Err() == nil {
				log.Printf("Accept error: %v", err)
			}
			return
		}

		conn.RawConnectionsTotal.WithLabelValues(l.proto.String(), l.IPProto(), l.listener.Addr().String()).Inc()
		l.handle(func() *handoff.TCPConn {
			return l.handleConnection(connection, nil)
		})
	}
}

// handle runs handler, which returns the connection if it has to be handed off
// rather than being done.
func (l *Listener) handle(handler func() *handoff.TCPConn) {
	l.handlers.Go(func() {
		state := handler()
		if state == nil {
			return
		}
		l.handedOffLock.Lock()
		defer l.handedOffLock.Unlock()
		l.handedOff = append(l.handedOff, state)
	})
}

func (l *Listener) Handoff() (*handoff.Listener, error) {
	l.stop()
	_ = l.listener.SetDeadline(conn.Interrupted)

	// Until Start has returned, there may be new handlers
	l.acceptLock.Lock()
	defer l.acceptLock.Unlock()
	l.handlers.Wait()

	socket, err := handoff.NewSocket(l.listener)
	if err != nil {
		return nil, err
	}
	_ = l.listener.Close()

	return &handoff.Listener{
		Proto:  l.proto,
		Addr:   l.addr,
		Socket: socket,
		// Those that Start didn't get to are passed on as they are
		Conns: append(l.handedOff, l.inherited...),
	}, nil
}

// interruptible makes a handoff interrupt reads and writes on c, until the
// returned function is called. The deadlines of c must not be changed by
// anything but clearReadDeadline meanwhile.
func (l *Listener) interruptible(c net.Conn) (stop func() bool) {
	return context.AfterFunc(l.stopCtx, func() {
		_ = c.SetDeadline(conn.Interrupted)
	})
}

func (l *Listener) clearReadDeadline(c net.Conn) {
	_ = c.SetReadDeadline(time.Time{})
	if l.stopCtx.Err() != nil {
		// This may have undone the interruption
		_ = c.SetReadDeadline(conn.Interrupted)
	}
}

// prefixConn is a connection some data was already read from.
type prefixConn struct {
	net.Conn
	reader io.Reader
}

func (c *prefixConn) Read(b []byte) (int, error) {
	return c.reader.Read(b)
}

func (l *Listener) IPProto() string {
	return "TCP"
}

func (l *Listener) Addr() net.Addr {
	return l.listener.Addr()
}

func (l *Listener) Close() error {
	return l.listener.Close()
}
