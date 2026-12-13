package modules

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/FoxDenHome/core/dashboard/internal/config"
	"github.com/FoxDenHome/core/dashboard/internal/promtext"
	"github.com/FoxDenHome/core/dashboard/internal/rack"
)

// tinytime (FoxDen/tinytime) is the GPS time server: ESP32-P4 firmware that
// disciplines the EMAC's PTP clock to GPS PPS, and serves NTP and PTP from it.
// It has no node_exporter, only its own tinytime_* metrics on its HTTP port.

const (
	// phcOffsetWarn/Crit judge the PTP clock's offset from GPS at the last
	// PPS edge. Locked, it holds about ±200 ns.
	phcOffsetWarn = 1e-6
	phcOffsetCrit = 100e-6
)

type tinytimeOptions struct {
	// Metrics is the metrics URL. Defaults to http://<address>/metrics.
	Metrics string `json:"metrics"`
}

type tinytime struct {
	env  *Env
	dev  *config.Device
	opts tinytimeOptions
}

func init() {
	register(Spec{
		Name:        "tinytime",
		Description: "tinytime GPS time server (ESP32-P4, NTP and PTP grandmaster). Meant to sit on a shelf. Options: metrics (URL).",
		Height:      1,
		New: func(env *Env, dev *config.Device) (Driver, error) {
			opts, err := decodeOptions(dev, tinytimeOptions{})
			if err != nil {
				return nil, err
			}
			if opts.Metrics == "" && dev.Address != "" {
				opts.Metrics = fmt.Sprintf("http://%s/metrics", dev.Address)
			}
			return &tinytime{env: env, dev: dev, opts: opts}, nil
		},
	})
}

func (*tinytime) Skeleton() rack.State {
	return rack.State{Status: rack.StatusUnknown, Faceplate: []rack.Group{tinytimeLEDs()}}
}

// tinytimeLEDs is the faceplate: GPS, PPS, Lock and PTP LEDs, all unknown.
func tinytimeLEDs() rack.Group {
	led := rack.Group{ID: "timing", Kind: rack.KindLED, Label: "Timing", Rows: 4}
	for _, l := range []struct{ id, label string }{{"gps", "GPS"}, {"pps", "PPS"}, {"lock", "Lock"}, {"ptp", "PTP"}} {
		led.Slots = append(led.Slots, rack.Slot{ID: l.id, Label: l.label, Status: rack.StatusUnknown})
	}
	return led
}

func (t *tinytime) Poll(ctx context.Context) (rack.State, error) {
	if t.opts.Metrics == "" {
		return rack.State{}, fmt.Errorf("no address or metrics URL")
	}
	m, err := promtext.Fetch(ctx, t.env.HTTP, t.opts.Metrics)
	if err != nil {
		return rack.State{}, err
	}
	return tinytimeState(m), nil
}

// GGA fix quality (NMEA 0183).
var ggaFixQuality = map[float64]string{
	0: "invalid", 1: "GPS", 2: "DGPS", 3: "PPS", 4: "RTK fixed", 5: "RTK float", 6: "dead reckoning", 7: "manual", 8: "simulated",
}

// tinytimeState builds the device's state from one scrape. Metrics it doesn't
// find are left out.
func tinytimeState(m promtext.Metrics) rack.State {
	st := rack.State{Status: rack.StatusOK}
	var summary []string
	led := tinytimeLEDs()
	leds := map[string]*rack.Slot{}
	for i := range led.Slots {
		leds[led.Slots[i].ID] = &led.Slots[i]
	}

	sys := rack.Section{Title: "System"}
	if info := m.Find("tinytime_build_info", nil); len(info) > 0 {
		sys.Add("Firmware", info[0].Labels["version"])
	}
	if v, ok := m.Value("tinytime_uptime_seconds", nil); ok {
		sys.Add("Uptime", formatDuration(time.Duration(v)*time.Second))
	}
	if v, ok := m.Value("tinytime_free_heap_bytes", nil); ok {
		sys.Add("Free heap", formatBytes(v))
	}

	gnss := rack.Section{Title: "GNSS"}
	if fix, ok := m.Value("tinytime_gps_fix", nil); ok {
		s, text := rack.StatusOK, "valid"
		if fix != 1 {
			s, text = rack.StatusCrit, "no fix"
		}
		if q, ok := m.Value("tinytime_gps_fix_quality", nil); ok && fix == 1 {
			text += ", " + enumText(ggaFixQuality, q)
		}
		gnss.AddStatus("Fix", text, s)
		leds["gps"].Status = s
	}
	if used, ok := m.Value("tinytime_gps_satellites", nil); ok {
		s := rack.StatusOK
		switch {
		case used == 0:
			s = rack.StatusCrit
		case used < 3:
			s = rack.StatusWarn
		}
		gnss.AddStatus("Satellites used", formatFloat(used, ""), s)
		leds["gps"].Status = rack.Worst(leds["gps"].Status, s)
		leds["gps"].Value = fmt.Sprintf("%.0f sats", used)
		summary = append(summary, fmt.Sprintf("%.0f sats", used))
	}
	// u-blox reports 99.99, NMEA's "unknown", in time mode.
	if v, ok := m.Value("tinytime_gps_hdop", nil); ok && v < 99.9 {
		gnss.Add("HDOP", strconv.FormatFloat(v, 'f', 2, 64))
	}
	if v, ok := m.Value("tinytime_nmea_lines_total", nil); ok {
		gnss.Add("NMEA lines", formatFloat(v, ""))
	}
	if v, ok := m.Value("tinytime_nmea_bad_checksum_total", nil); ok {
		gnss.Add("Bad checksums", formatFloat(v, ""))
	}
	if v, ok := m.Value("tinytime_gps_i2c_errors_total", nil); ok {
		gnss.Add("I2C errors", formatFloat(v, ""))
	}

	clock := rack.Section{Title: "PTP clock"}
	if v, ok := m.Value("tinytime_pps_present", nil); ok {
		s, text := rack.StatusOK, "present"
		if v != 1 {
			s, text = rack.StatusCrit, "missing"
		}
		clock.AddStatus("PPS", text, s)
		leds["pps"].Status = s
	}
	if v, ok := m.Value("tinytime_locked", nil); ok {
		s, text := rack.StatusOK, "locked"
		if v != 1 {
			s, text = rack.StatusCrit, "unlocked"
		}
		clock.AddStatus("Locked to GPS", text, s)
		leds["lock"].Status = s
	}
	if off, ok := m.Value("tinytime_offset_seconds", nil); ok {
		s := rack.StatusOK
		switch a := math.Abs(off); {
		case a >= phcOffsetCrit:
			s = rack.StatusCrit
		case a >= phcOffsetWarn:
			s = rack.StatusWarn
		}
		clock.AddStatus("Offset at last PPS", formatSeconds(off), s)
		leds["lock"].Status = rack.Worst(leds["lock"].Status, s)
		leds["lock"].Value = formatSeconds(off)
		summary = append(summary, formatSeconds(off))
	}
	if v, ok := m.Value("tinytime_frequency_ppb", nil); ok {
		clock.Add("Frequency correction", formatPPM(v/1e3))
	}
	if v, ok := m.Value("tinytime_clock_steps_total", nil); ok {
		clock.Add("Clock steps", formatFloat(v, ""))
	}
	edges, okE := m.Value("tinytime_pps_edges_total", nil)
	matched, okM := m.Value("tinytime_pps_matched_total", nil)
	if okE && okM {
		clock.Add("PPS edges", fmt.Sprintf("%.0f, %.0f matched to GPS time", edges, matched))
	}
	if v, ok := m.Value("tinytime_read_window_seconds", nil); ok {
		clock.Add("Read window", formatSeconds(v))
	}
	if v, ok := m.Value("tinytime_pps_read_retries_total", nil); ok {
		clock.Add("Read retries", formatFloat(v, ""))
	}

	ntp := rack.Section{Title: "NTP"}
	for _, c := range []struct{ metric, key string }{
		{"tinytime_ntp_requests_total", "Requests"},
		{"tinytime_ntp_replies_total", "Replies"},
		{"tinytime_ntp_dropped_unsynced_total", "Dropped while unlocked"},
		{"tinytime_ntp_malformed_total", "Malformed"},
	} {
		if v, ok := m.Value(c.metric, nil); ok {
			ntp.Add(c.key, formatFloat(v, ""))
		}
	}

	ptp := rack.Section{Title: "PTP"}
	if v, ok := m.Value("tinytime_ptp_running", nil); ok {
		// The grandmaster starts at the first lock, so it's only missing
		// for a reason of its own once the clock is locked.
		locked, _ := m.Value("tinytime_locked", nil)
		s, text := rack.StatusOK, "yes"
		switch {
		case v == 1:
		case locked == 1:
			s, text = rack.StatusCrit, "no"
		default:
			s, text = rack.StatusWarn, "no, waiting for lock"
		}
		ptp.AddStatus("Grandmaster running", text, s)
		leds["ptp"].Status = s
	}

	for _, sec := range []rack.Section{sys, gnss, clock, ntp, ptp} {
		if len(sec.Rows) == 0 {
			continue
		}
		st.Sections = append(st.Sections, sec)
		for _, r := range sec.Rows {
			st.Status = rack.Worst(st.Status, r.Status)
		}
	}
	st.Faceplate = []rack.Group{led}
	st.Summary = strings.Join(summary, " · ")
	return st
}

// formatSeconds renders small signed durations with a fitting SI prefix.
func formatSeconds(v float64) string {
	a := math.Abs(v)
	switch {
	case math.IsNaN(v):
		return "—"
	case a == 0:
		return "0 s"
	case a < 1e-6:
		return fmt.Sprintf("%.0f ns", v*1e9)
	case a < 1e-3:
		return fmt.Sprintf("%.1f µs", v*1e6)
	case a < 1:
		return fmt.Sprintf("%.2f ms", v*1e3)
	}
	return fmt.Sprintf("%.3f s", v)
}

func formatPPM(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64) + " ppm"
}
