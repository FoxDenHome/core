package reg

import (
	"fmt"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
	"github.com/FoxDenHome/core/foxingress/conn/tcp"
	"github.com/FoxDenHome/core/foxingress/conn/udp"
)

func GetListenerForProto(host string, proto config.BackendProtocol) (listener conn.Listener, err error) {
	switch proto {
	case config.PROTO_HTTP, config.PROTO_HTTPS:
		listener, err = tcp.NewListener(host, proto)
	case config.PROTO_QUIC:
		listener, err = udp.NewListener(host, proto)
	default:
		return nil, fmt.Errorf("unknown protocol %v", proto)
	}

	return
}
