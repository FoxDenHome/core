package config

import "net"

var staticUsers map[string]*OAuthUserInfo

func extractIP(addr net.Addr) net.IP {
	switch convAddr := addr.(type) {
	case *net.TCPAddr:
		return convAddr.IP
	case *net.UDPAddr:
		return convAddr.IP
	case *net.IPAddr:
		return convAddr.IP
	default:
		return net.IPv4(0, 0, 0, 0)
	}
}

func GetStaticUserInfo(username string, remoteAddr net.Addr) *OAuthUserInfo {
	userInfo := staticUsers[username]
	for userInfo == nil {
		return nil
	}

	remoteIP := extractIP(remoteAddr)

	for _, ip := range userInfo.AllowedIPs {
		if ip.Equal(remoteIP) {
			return userInfo
		}
	}
	return nil
}
