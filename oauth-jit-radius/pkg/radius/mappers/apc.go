package mappers

import (
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/radius/vendor"
	"layeh.com/radius"
)

func (am) APC(packet *radius.Packet, info *config.OAuthUserInfo) (bool, error) {
	var apcServiceType vendor.APCServiceType

	level := info.GetAccessLevel()
	if level >= config.ACCESS_LEVEL_ADMIN {
		apcServiceType = vendor.APCServiceType_Value_Admin
	} else if level >= config.ACCESS_LEVEL_VIEWER {
		apcServiceType = vendor.APCServiceType_Value_ReadOnly
	} else {
		return false, nil
	}

	return true, vendor.APCServiceType_Set(packet, apcServiceType)
}
