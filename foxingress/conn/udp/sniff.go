package udp

import (
	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/gaukas/clienthellod"
)

// HostSniffer extracts the target hostname from the first datagram of a
// connection. It is the UDP counterpart to vhost.Info on the TCP side.
//
// A sniffer that returns an error leaves the connection open: the hostname may
// still arrive in a later datagram.
type HostSniffer func(pkt []byte) (string, error)

var sniffers = map[config.BackendProtocol]HostSniffer{
	config.PROTO_QUIC: SniffQUIC,
}

// RegisterSniffer installs the sniffer for a UDP-based protocol, replacing any
// existing one, and returns the sniffer it replaced. It is the extension point
// for adding UDP protocols, and lets tests drive the forwarding path without
// synthesizing protocol-specific handshakes.
//
// It is not safe to call while a listener for proto is running.
func RegisterSniffer(proto config.BackendProtocol, s HostSniffer) HostSniffer {
	previous := sniffers[proto]
	if s == nil {
		delete(sniffers, proto)
	} else {
		sniffers[proto] = s
	}
	return previous
}

// SniffQUIC reads the SNI out of a QUIC Client Initial Packet.
func SniffQUIC(pkt []byte) (string, error) {
	qHello, err := clienthellod.ParseQUICCIP(pkt)
	if err != nil {
		return "", err
	}
	return qHello.QCH.ServerName, nil
}
