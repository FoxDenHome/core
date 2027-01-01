package meet

import (
	"net"
	"net/netip"
)

type udpPeer struct {
	socket *net.UDPConn
	from   netip.AddrPort
}

func (p udpPeer) send(datagram []byte)    { _, _ = p.socket.WriteToUDPAddrPort(datagram, p.from) }
func (p udpPeer) key() string             { return "udp " + p.from.String() }
func (p udpPeer) host() string            { return hostOf(p.from.Addr()) }
func (p udpPeer) address() netip.AddrPort { return p.from }

func hostOf(a netip.Addr) string {
	if a.Is6() {
		if network, err := a.Prefix(64); err == nil {
			return network.String()
		}
	}
	return a.String()
}

// ServeUDP takes datagrams until the socket is closed.
func (s *Server) ServeUDP(socket *net.UDPConn) error {
	data := make([]byte, 2048)
	for {
		n, from, err := socket.ReadFromUDPAddrPort(data)
		if err != nil {
			if from.IsValid() { // one that couldn't be delivered, not the socket's end
				continue
			}
			return err
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		s.hear(udpPeer{socket, from}, data[:n])
	}
}
