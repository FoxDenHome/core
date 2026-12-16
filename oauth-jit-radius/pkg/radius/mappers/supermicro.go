package mappers

import (
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"layeh.com/radius"
	"layeh.com/radius/rfc2865"
)

func (am) SuperMicro(packet *radius.Packet, info *config.OAuthUserInfo) (bool, error) {
	sMicroPerms := ""
	level := info.GetAccessLevel()
	if level >= config.ACCESS_LEVEL_ADMIN {
		sMicroPerms = "H=4, I=4"
	} else if level >= config.ACCESS_LEVEL_VIEWER {
		sMicroPerms = "H=2, I=2"
	} else {
		return false, nil
	}

	if sMicroPerms == "" {
		return false, nil
	}

	packet.Add(rfc2865.VendorSpecific_Type, radius.Attribute(sMicroPerms))
	return true, nil
}
