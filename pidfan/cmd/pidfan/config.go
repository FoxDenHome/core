package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/FoxDenHome/core/pidfan/internal/control"
	"github.com/FoxDenHome/core/pidfan/internal/output"
)

type zoneConfig struct {
	control.ZoneConfig
	// One of these: channels of the OpenLinkHub device, or all fans of the CrOS EC
	OpenLinkHub []int `json:"openLinkHub"`
	CrosEC      bool  `json:"crosEc"`
}

type config struct {
	// Interval is the time between updates (s)
	Interval    float64             `json:"interval"`
	OpenLinkHub *output.OpenLinkHub `json:"openLinkHub"`
	Zones       []zoneConfig        `json:"zones"`
}

func loadConfig(path string) (*config, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var c config
	if err := decoder.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *config) validate() error {
	if c.Interval < 0.1 || c.Interval > 5 {
		return fmt.Errorf("interval must be from 0.1 to 5 s")
	}
	if len(c.Zones) == 0 {
		return fmt.Errorf("no zones")
	}
	crosEC := 0
	channels := map[int]string{}
	for _, z := range c.Zones {
		if err := z.Validate(); err != nil {
			return err
		}
		if z.CrosEC == (len(z.OpenLinkHub) > 0) {
			return fmt.Errorf("zone %s: needs either openLinkHub channels or crosEc", z.Name)
		}
		if len(z.OpenLinkHub) > 0 && c.OpenLinkHub == nil {
			return fmt.Errorf("zone %s: openLinkHub isn't configured", z.Name)
		}
		for _, channel := range z.OpenLinkHub {
			if other, ok := channels[channel]; ok {
				return fmt.Errorf("channel %d is in both zone %s and %s", channel, other, z.Name)
			}
			channels[channel] = z.Name
		}
		if z.CrosEC {
			crosEC++
		}
		for _, l := range z.Loops {
			kind, _, _ := strings.Cut(l.Sensor, ":")
			if kind != "hwmon" && (kind != "openlinkhub" || c.OpenLinkHub == nil) {
				return fmt.Errorf("zone %s: loop %s: unknown sensor %s", z.Name, l.Name, l.Sensor)
			}
		}
	}
	if crosEC > 1 {
		return fmt.Errorf("the EC's fans can only be in one zone")
	}
	return nil
}
