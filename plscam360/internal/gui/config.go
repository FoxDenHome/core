package gui

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/FoxDenHome/core/plscam360/internal/link2"
)

// Preset is a saved gimbal position, in V4L2 units: pan and tilt in
// arcseconds, zoom in hundredths.
type Preset struct {
	Name string `json:"name"`
	Pan  int32  `json:"pan"`
	Tilt int32  `json:"tilt"`
	Zoom int32  `json:"zoom"`
}

// config is what plscam360 remembers between runs.
type config struct {
	// Mode is the framing mode applied whenever an app opens the camera.
	Mode    link2.Mode `json:"mode"`
	Presets []Preset   `json:"presets,omitempty"`
	// Sections are the popup sections' open (true) or closed state, by
	// title, where the user changed it.
	Sections map[string]bool `json:"sections,omitempty"`
}

// configPath is $XDG_CONFIG_HOME/plscam360/config.json.
func configPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "plscam360", "config.json"), nil
}

func loadConfig(path string) (config, error) {
	var c config
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

// save writes the config atomically.
func (c config) save(path string) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
