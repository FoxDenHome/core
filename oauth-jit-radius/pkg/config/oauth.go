package config

import (
	"net"
	"time"

	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/shared"
)

type OAuthUserInfo struct {
	Username   string               `json:"preferred_username" yaml:"username"`
	Groups     []string             `json:"groups" yaml:"groups"`
	Password   shared.StringWithEnv `yaml:"password"`
	AllowedIPs []net.IP             `yaml:"allowed_ips"`
	Expiry     time.Time
}

type AccessLevel uint8

const (
	ACCESS_LEVEL_NONE   AccessLevel = 0
	ACCESS_LEVEL_VIEWER AccessLevel = iota
	ACCESS_LEVEL_ADMIN  AccessLevel = iota
)

func (i *OAuthUserInfo) HasGroup(group string) bool {
	for _, g := range i.Groups {
		if g == group {
			return true
		}
	}
	return false
}

func (i *OAuthUserInfo) GetAccessLevel() AccessLevel {
	cfg := GetConfig()
	adminGroup := string(cfg.OAuth.AdminGroup)
	viewerGroup := string(cfg.OAuth.ViewerGroup)

	level := ACCESS_LEVEL_NONE
	for _, group := range i.Groups {
		if group == "" {
			// Just in case, so we can never positiviely match an empty group
			continue
		}

		switch group {
		case adminGroup:
			return ACCESS_LEVEL_ADMIN
		case viewerGroup:
			if level < ACCESS_LEVEL_VIEWER {
				level = ACCESS_LEVEL_VIEWER
			}
		}
	}
	return level
}
