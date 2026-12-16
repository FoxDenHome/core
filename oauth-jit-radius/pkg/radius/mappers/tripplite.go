package mappers

import (
	"fmt"

	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/radius/vendor"
	"layeh.com/radius"
)

func (am) TrippLite(packet *radius.Packet, info *config.OAuthUserInfo) (bool, error) {
	level := info.GetAccessLevel()
	var kvmRole string
	if level >= config.ACCESS_LEVEL_ADMIN {
		kvmRole = "admin"
	} else if level >= config.ACCESS_LEVEL_VIEWER {
		kvmRole = "user"
	} else {
		return false, nil
	}
	kvmACL := fmt.Sprintf("kvmrole:%s,kvmports:*,kvmtelports:*,vm_ports:*", kvmRole)
	return true, vendor.TrippLiteKVMACL_SetString(packet, kvmACL)
}
