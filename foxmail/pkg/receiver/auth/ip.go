package auth

import (
	"fmt"
	"net"
)

type IP struct {
	Subnets map[string][]*net.IPNet
}

func getIP(addr net.Addr) (net.IP, error) {
	switch ipAddr := addr.(type) {
	case *net.UDPAddr:
		return ipAddr.IP, nil
	case *net.TCPAddr:
		return ipAddr.IP, nil
	}
	return net.IPv4zero, fmt.Errorf("unsupported address type: %T (%v)", addr, addr)
}

func (i *IP) CanSend(user Target, from string) (bool, error) {
	remoteIP, err := getIP(user.RemoteAddress())
	if err != nil {
		return false, err
	}

	for _, ipNet := range i.Subnets[from] {
		if ipNet.Contains(remoteIP) {
			return true, nil
		}
	}
	return false, nil
}

func (i *IP) SupportsUserPassword() bool {
	return false
}
