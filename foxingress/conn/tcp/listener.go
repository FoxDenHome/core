package tcp

import (
	"context"
	"errors"
	"log"
	"net"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
)

// clientHeaderTimeout bounds how long a client may take to send the data we
// sniff the hostname from
const clientHeaderTimeout = 10 * time.Second

type Listener struct {
	listener      net.Listener
	proto         config.BackendProtocol
	headerTimeout time.Duration
}

var _ conn.Listener = &Listener{}

func NewListener(addr string, proto config.BackendProtocol) (*Listener, error) {
	if proto == config.PROTO_QUIC {
		return nil, errors.New("TCP listener does not support QUIC")
	}

	listenConfig := net.ListenConfig{Control: listenControl}
	listener, err := listenConfig.Listen(context.Background(), "tcp", addr)
	if err != nil {
		return nil, err
	}

	return &Listener{
		listener:      listener,
		proto:         proto,
		headerTimeout: clientHeaderTimeout,
	}, nil
}

func (l *Listener) Start() {
	for {
		connection, err := l.listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				log.Printf("Accept error: %v", err)
			}
			return
		}

		go l.handleConnection(connection)
	}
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
