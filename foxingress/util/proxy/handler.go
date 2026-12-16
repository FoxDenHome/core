package proxy

import (
	"fmt"
	"io"
	"net"
	"net/netip"
)

type Addressable interface {
	LocalAddr() net.Addr
	RemoteAddr() net.Addr
}

func getIP(addr net.Addr) (netip.AddrPort, Transport, error) {
	switch ipAddr := addr.(type) {
	case *net.UDPAddr:
		return ipAddr.AddrPort(), ProxyDgram, nil
	case *net.TCPAddr:
		return ipAddr.AddrPort(), ProxyStream, nil
	}
	return netip.AddrPort{}, 0, fmt.Errorf("unsupported address type: %T (%v)", addr, addr)
}

func ConnPayload(clientConn Addressable) ([]byte, error) {
	remoteAddr, proto, err := getIP(clientConn.RemoteAddr())
	if err != nil {
		return nil, err
	}
	localAddr, _, err := getIP(clientConn.LocalAddr())
	if err != nil {
		return nil, err
	}

	return MakePayload(proto, remoteAddr, localAddr)
}

func WriteConn(clientConn Addressable, backendConn io.Writer) error {
	payload, err := ConnPayload(clientConn)
	if err != nil {
		return err
	}
	_, err = backendConn.Write(payload)
	return err
}
