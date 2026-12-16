package config

import (
	"os"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Matchers []struct {
		Subnets []string      `yaml:"subnets"` // CIDR
		Secret  StringWithEnv `yaml:"secret"`
		Mapper  string        `yaml:"mapper"`
	} `yaml:"matchers"`

	Radius struct {
		PasswordExpiry StringWithEnv `yaml:"password_expiry"` // Duration string, e.g., "1h", "30m"
	} `yaml:"radius"`

	StaticUsers []*OAuthUserInfo `yaml:"static_users"`

	// Kerberos lets clients with a ticket get credentials without the OAuth
	// redirect dance (GET /api/credentials with Negotiate).
	Kerberos struct {
		Keytab    StringWithEnv `yaml:"keytab"`
		Principal string        `yaml:"principal"` // e.g. HTTP/radius.example.com
		Realm     string        `yaml:"realm"`
		// Groups maps users of the realm to their groups, as OAuth would
		// report them. Users not listed get nothing.
		Groups map[string][]string `yaml:"groups"`
	} `yaml:"kerberos"`

	OAuth struct {
		UserInfoURL StringWithEnv `yaml:"userinfo_url"`
		TokenURL    StringWithEnv `yaml:"token_url"`
		AuthURL     StringWithEnv `yaml:"auth_url"`
		RedirectURL StringWithEnv `yaml:"redirect_url"`

		Scopes       []string      `yaml:"scopes"`
		ClientID     StringWithEnv `yaml:"client_id"`
		ClientSecret StringWithEnv `yaml:"client_secret"`

		AdminGroup  StringWithEnv `yaml:"admin_group"`
		ViewerGroup StringWithEnv `yaml:"viewer_group"`

		ServerAddr StringWithEnv `yaml:"server_addr"` // e.g., ":8080"
		TLS        struct {
			CertFile string `yaml:"cert_file"`
			KeyFile  string `yaml:"key_file"`
		} `yaml:"tls"`
	}
}

var globalConfig *Config

// Load reads the configuration from path.
func Load(path string) error {
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() {
		_ = fh.Close()
	}()

	decoder := yaml.NewDecoder(fh)
	decoder.KnownFields(true)

	cfg := &Config{}
	if err := decoder.Decode(cfg); err != nil {
		return err
	}
	SetConfig(cfg)
	return nil
}

// SetConfig makes cfg the configuration in use.
func SetConfig(cfg *Config) {
	globalConfig = cfg
	staticUsers = make(map[string]*OAuthUserInfo)
	for _, user := range cfg.StaticUsers {
		staticUsers[user.Username] = user
	}
}

type StringWithEnv string

func (e *StringWithEnv) UnmarshalYAML(value *yaml.Node) error {
	var str string
	if err := value.Decode(&str); err != nil {
		return err
	}
	*e = StringWithEnv(os.ExpandEnv(str))
	return nil
}

func GetConfig() *Config {
	return globalConfig
}
