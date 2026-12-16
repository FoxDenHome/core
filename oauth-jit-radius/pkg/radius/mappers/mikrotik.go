package mappers

import (
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/radius/vendor"
	"layeh.com/radius"
)

func (am) Mikrotik(packet *radius.Packet, info *config.OAuthUserInfo) (bool, error) {
	mtikGroup := ""

	level := info.GetAccessLevel()
	if level >= config.ACCESS_LEVEL_ADMIN {
		mtikGroup = "full"
	} else if level >= config.ACCESS_LEVEL_VIEWER {
		mtikGroup = "read"
	} else {
		return false, nil
	}

	return true, vendor.MikrotikGroup_AddString(packet, mtikGroup)
}
