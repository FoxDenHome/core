package mappers

import (
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/radius/vendor"
	"layeh.com/radius"
)

const (
	EATON_LEVEL_NONE     = 0
	EATON_LEVEL_VIEWER   = 1
	EATON_LEVEL_OPERATOR = 2
	EATON_LEVEL_ADMIN    = 3
)

func (am) Eaton(packet *radius.Packet, info *config.OAuthUserInfo) (bool, error) {
	var eatonAccessLevel vendor.EatonAccessLevel

	level := info.GetAccessLevel()
	if level >= config.ACCESS_LEVEL_ADMIN {
		eatonAccessLevel = vendor.EatonAccessLevel_Value_Admin
	} else if level >= config.ACCESS_LEVEL_VIEWER {
		eatonAccessLevel = vendor.EatonAccessLevel_Value_Viewer
	} else {
		return false, nil
	}

	return true, vendor.EatonAccessLevel_Set(packet, eatonAccessLevel)
}
