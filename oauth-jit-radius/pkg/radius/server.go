package radius

import (
	"log"
	"net"

	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/radius/mappers"
	"layeh.com/radius"
)

func ListenAndServe() {
	matcherList := &RadiusMatcherList{
		matchers: []*RadiusMatcher{},
		cache:    make(map[string]*RadiusMatcher),
	}

	for _, matcherConfig := range config.GetConfig().Matchers {
		matcher := &RadiusMatcher{
			Subnets: []net.IPNet{},
			Secret:  string(matcherConfig.Secret),
			Mapper:  mappers.GetByName(matcherConfig.Mapper),
		}
		for _, subnetStr := range matcherConfig.Subnets {
			_, subnet, err := net.ParseCIDR(subnetStr)
			if err != nil {
				log.Fatalf("Invalid subnet CIDR %q: %v", subnetStr, err)
			}
			matcher.Subnets = append(matcher.Subnets, *subnet)
		}
		matcherList.matchers = append(matcherList.matchers, matcher)
	}

	server := radius.PacketServer{
		Handler:      matcherList,
		SecretSource: matcherList,
	}

	log.Printf("Starting RADIUS server on :1812")
	if err := server.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
