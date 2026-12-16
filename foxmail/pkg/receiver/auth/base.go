package auth

import (
	"log"
	"net"

	"github.com/FoxDenHome/core/foxmail/pkg/config"
)

type Target interface {
	RemoteAddress() net.Addr
	Username() string
	Password() string
}

type Authenticator interface {
	SupportsUserPassword() bool
	CanSend(target Target, from string) (bool, error)
}

func Get() Authenticator {
	cfg := config.Get().Receiver.Auth

	parsedSubnets := make(map[string][]*net.IPNet)
	for addr, subnetStrs := range cfg.Subnets {
		parsedSubnets[addr] = make([]*net.IPNet, 0, len(subnetStrs))
		for _, subnetStr := range subnetStrs {
			_, subnet, err := net.ParseCIDR(subnetStr)
			if err != nil {
				log.Panicf("cannot parse %s as subnet: %v", subnetStr, err)
			}
			parsedSubnets[addr] = append(parsedSubnets[addr], subnet)
		}
	}

	return &IP{
		Subnets: parsedSubnets,
	}
}
