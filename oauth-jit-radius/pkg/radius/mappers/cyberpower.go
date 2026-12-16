package mappers

import (
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/radius/vendor"
	"layeh.com/radius"
)

func (am) CyberPower(packet *radius.Packet, info *config.OAuthUserInfo) (bool, error) {
	var cyberServiceType vendor.CyberPowerServiceType

	level := info.GetAccessLevel()
	if level >= config.ACCESS_LEVEL_ADMIN {
		cyberServiceType = vendor.CyberPowerServiceType_Value_Admin
	} else if level >= config.ACCESS_LEVEL_VIEWER {
		cyberServiceType = vendor.CyberPowerServiceType_Value_Viewer
	} else {
		return false, nil
	}

	return true, vendor.CyberPowerServiceType_Set(packet, cyberServiceType)
}
