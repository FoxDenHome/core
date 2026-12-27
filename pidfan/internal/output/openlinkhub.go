// Package output sets the duty of fans.
package output

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/FoxDenHome/core/pidfan/internal/sensor"
)

// OpenLinkHub is a Corsair hub behind OpenLinkHub's API. OpenLinkHub needs "manual": true
// in its config, or it runs its own curves and refuses ours.
type OpenLinkHub struct {
	URL    string `json:"url"`
	Device string `json:"device"`

	temperatures map[string]float64
	err          error
}

var client = &http.Client{Timeout: 3 * time.Second}

func (o *OpenLinkHub) request(ctx context.Context, method, path string, body, into any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(o.URL, "/")+path, reader)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("OpenLinkHub: %s %s: %s: %w", method, path, resp.Status, err)
	}
	return nil
}

// Refresh reads all of the hub's temperatures, for the Reads until the next Refresh.
func (o *OpenLinkHub) Refresh(ctx context.Context) {
	var answer struct {
		Device struct {
			Devices map[string]struct {
				Temperature float64 `json:"temperature"`
			} `json:"devices"`
		} `json:"device"`
	}
	o.temperatures = map[string]float64{}
	if o.err = o.request(ctx, http.MethodGet, "/api/devices/"+o.Device, nil, &answer); o.err != nil {
		return
	}
	for channel, device := range answer.Device.Devices {
		o.temperatures[channel] = device.Temperature
	}
}

// Read returns the temperature of a channel: the coolant's for a pump, the air's for a fan.
func (o *OpenLinkHub) Read(channel string) (float64, error) {
	if o.err != nil {
		return 0, o.err
	}
	value, ok := o.temperatures[channel]
	if !ok {
		return 0, fmt.Errorf("OpenLinkHub has no channel %s", channel)
	}
	return value, sensor.Plausible(value)
}

// Set sets the duty (%) of channels.
func (o *OpenLinkHub) Set(ctx context.Context, channels []int, duty float64) error {
	for _, channel := range channels {
		var answer struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		}
		body := map[string]any{"deviceId": o.Device, "channelId": channel, "value": int(math.Round(duty))}
		if err := o.request(ctx, http.MethodPost, "/api/speed/manual", body, &answer); err != nil {
			return err
		}
		if answer.Status != 1 {
			return fmt.Errorf("OpenLinkHub: channel %s: %s", strconv.Itoa(channel), answer.Message)
		}
	}
	return nil
}
