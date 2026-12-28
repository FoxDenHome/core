package reg

import (
	"fmt"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
	"github.com/FoxDenHome/core/foxingress/conn/tcp"
	"github.com/FoxDenHome/core/foxingress/conn/udp"
	"github.com/FoxDenHome/core/foxingress/internal/handoff"
)

// GetListenerForProto starts listening on host. It continues the connections of
// inherited, which may be nil, and its socket, too, if that is for this address.
func GetListenerForProto(host string, proto config.BackendProtocol, inherited *handoff.Listener) (listener conn.Listener, err error) {
	switch proto {
	case config.PROTO_HTTP, config.PROTO_HTTPS:
		listener, err = tcp.NewListener(host, proto, inherited)
	case config.PROTO_QUIC:
		listener, err = udp.NewListener(host, proto, inherited)
	default:
		return nil, fmt.Errorf("unknown protocol %v", proto)
	}

	return
}
