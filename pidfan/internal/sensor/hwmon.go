// Package sensor reads temperatures from the kernel's hwmon.
package sensor

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Hwmon reads temperatures by chip name and label ("k10temp/Tctl"), as the numbers in
// hwmonN and tempN_input change between boots.
type Hwmon struct {
	Root  string // /sys/class/hwmon
	paths map[string][]string
}

// Read returns a temperature in °C: the highest, if several chips have the label.
func (h *Hwmon) Read(name string) (float64, error) {
	paths, ok := h.paths[name]
	if !ok {
		var err error
		if paths, err = h.find(name); err != nil {
			return 0, err
		}
		if h.paths == nil {
			h.paths = map[string][]string{}
		}
		h.paths[name] = paths
	}
	highest := math.Inf(-1)
	for _, path := range paths {
		value, err := readMilli(path)
		if err != nil {
			// The driver may be back under another number
			delete(h.paths, name)
			return 0, err
		}
		highest = math.Max(highest, value)
	}
	return highest, nil
}

func readMilli(path string) (float64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	milli, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	value := float64(milli) / 1000
	return value, Plausible(value)
}

// Plausible refuses what broken or powered down sensors return.
func Plausible(value float64) error {
	if math.IsNaN(value) || value < 1 || value > 150 {
		return fmt.Errorf("implausible temperature %.1f°C", value)
	}
	return nil
}

func (h *Hwmon) find(name string) ([]string, error) {
	chip, label, ok := strings.Cut(name, "/")
	if !ok {
		return nil, fmt.Errorf("hwmon sensor %q isn't CHIP/LABEL", name)
	}
	names, err := filepath.Glob(filepath.Join(h.Root, "hwmon*", "name"))
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, file := range names {
		if raw, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(raw)) != chip {
			continue
		}
		labels, err := filepath.Glob(filepath.Join(filepath.Dir(file), "temp*_label"))
		if err != nil {
			return nil, err
		}
		for _, file := range labels {
			if raw, err := os.ReadFile(file); err == nil && strings.TrimSpace(string(raw)) == label {
				paths = append(paths, strings.TrimSuffix(file, "_label")+"_input")
			}
		}
	}
	if len(paths) == 0 {
		return nil, errors.New("no hwmon sensor " + name)
	}
	return paths, nil
}
