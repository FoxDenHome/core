package config

import (
	"log"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

var DataDir string

type SmtpReceiver struct {
	Listener string `yaml:"listener"`
	Domain   string `yaml:"domain"`
	Greeting string `yaml:"greeting"`
}

type SenderDkim struct {
	Selector string   `yaml:"selector"`
	Domains  []string `yaml:"domains"`

	Ttl              time.Duration `yaml:"ttl"`
	Identifier       string        `yaml:"identifier"`
	RSAKeyBits       int           `yaml:"rsa-key-bits"`
	Headers          []string      `yaml:"headers"`
	Canonicalization struct {
		Body   string `yaml:"body"`
		Header string `yaml:"header"`
	} `yaml:"canonicalization"`
}

type SenderMtaSts struct {
	Enable      bool          `yaml:"enable"`
	CacheSize   int           `yaml:"cache-size"`
	MaxTTL      time.Duration `yaml:"max-ttl"`
	RequiredFor []string      `yaml:"required-for"`
}

type Config struct {
	Sender struct {
		Dkim       SenderDkim        `yaml:"dkim"`
		MtaSts     SenderMtaSts      `yaml:"mta-sts"`
		Proxy      string            `yaml:"proxy"`
		RequireTLS bool              `yaml:"require-tls"`
		Domain     string            `yaml:"domain"`
		Headers    map[string]string `yaml:"headers"`
	} `yaml:"sender"`

	Receiver struct {
		Auth struct {
			Subnets map[string][]string `yaml:"subnets"`
		} `yaml:"auth"`
		Smtp SmtpReceiver `yaml:"smtp"`
	} `yaml:"receiver"`

	Http struct {
		Listener string `yaml:"listener"`
	} `yaml:"http"`
}

var (
	configLoaded bool
	config       Config
)

func init() {
	DataDir = os.Getenv("DATA_DIR")
	if DataDir == "" {
		DataDir = "./data"
	}
}

func Get() *Config {
	if !configLoaded {
		cName := os.Getenv("CONFIG_FILE")
		if cName == "" {
			cName = "config.yml"
		}

		file, err := os.Open(cName)
		if err != nil {
			log.Fatalf("Could not open config file: %v", err)
		}
		decoder := yaml.NewDecoder(file)
		err = decoder.Decode(&config)
		if err != nil {
			log.Fatalf("Could not decode file: %v", err)
		}

		log.Printf("Loaded config from %s! Data dir = %s", cName, DataDir)
		configLoaded = true
	}

	return &config
}
