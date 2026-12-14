package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/FoxDenHome/core/dashboard/internal/config"
	"github.com/FoxDenHome/core/dashboard/internal/promtext"
	"github.com/FoxDenHome/core/dashboard/internal/rack"
)

// tinytime (FoxDen/tinytime) is the GPS time server: ESP32-P4 firmware that
// disciplines the EMAC's PTP clock to GPS PPS, and serves NTP and PTP from it.
// It has no node_exporter. Its tinytime_* metrics on /metrics carry the
// aggregates, and /status (JSON) the detail: time source statistics, every
// satellite, and the NTP and PTP clients. Firmware without /status still
// shows everything /metrics has.

const (
	// phcOffsetWarn/Crit judge the PTP clock's offset from GPS at the last
	// PPS edge. Locked, it holds about ±200 ns.
	phcOffsetWarn = 1e-6
	phcOffsetCrit = 100e-6

	// gnssStale is how old the receiver's polled detail may get before it
	// counts as missing (it's polled every second).
	gnssStale = 30 * time.Second

	// Clients seen less recently than this are shown as idle. 1024 s is
	// NTP's longest usual poll interval.
	ntpIdle = 1024 * time.Second
	ptpIdle = 60 * time.Second

	// counterSettle is how long a rise in an error counter warns for after
	// it last rose.
	counterSettle = time.Hour
)

type tinytimeOptions struct {
	// Metrics is the metrics URL. Defaults to http://<address>/metrics.
	Metrics string `json:"metrics"`
	// Status is the JSON detail URL. Defaults to http://<address>/status.
	Status string `json:"status"`
}

type tinytime struct {
	env  *Env
	dev  *config.Device
	opts tinytimeOptions

	// counters warns on error counters only while they're rising.
	counters *baseline
}

func init() {
	register(Spec{
		Name:        "tinytime",
		Description: "tinytime GPS time server (ESP32-P4, NTP and PTP grandmaster). Meant to sit on a shelf. Options: metrics, status (URLs).",
		Height:      1,
		New: func(env *Env, dev *config.Device) (Driver, error) {
			opts, err := decodeOptions(dev, tinytimeOptions{})
			if err != nil {
				return nil, err
			}
			if opts.Metrics == "" && dev.Address != "" {
				opts.Metrics = fmt.Sprintf("http://%s/metrics", dev.Address)
			}
			if opts.Status == "" && dev.Address != "" {
				opts.Status = fmt.Sprintf("http://%s/status", dev.Address)
			}
			return &tinytime{env: env, dev: dev, opts: opts, counters: &baseline{settle: counterSettle}}, nil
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

// errNoStatus is firmware from before /status.
var errNoStatus = errors.New("no /status")

func (t *tinytime) Poll(ctx context.Context) (rack.State, error) {
	if t.opts.Metrics == "" {
		return rack.State{}, fmt.Errorf("no address or metrics URL")
	}
	m, err := promtext.Fetch(ctx, t.env.HTTP, t.opts.Metrics)
	if err != nil {
		return rack.State{}, err
	}
	var detail *tinytimeStatus
	var detailErr error
	if t.opts.Status != "" {
		detail, detailErr = t.fetchStatus(ctx)
		if errors.Is(detailErr, errNoStatus) {
			detailErr = nil
		}
	}
	st := tinytimeState(m, detail, t.counters)
	if detailErr != nil {
		st.Sections = append(st.Sections, rack.Section{Title: "Detail", Rows: []rack.Row{
			{Key: "/status", Value: detailErr.Error(), Status: rack.StatusWarn},
		}})
		st.Status = rack.Worst(st.Status, rack.StatusWarn)
	}
	return st, nil
}

func (t *tinytime) fetchStatus(ctx context.Context) (*tinytimeStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.opts.Status, nil)
	if err != nil {
		return nil, err
	}
	resp, err := t.env.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, errNoStatus
	default:
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var s tinytimeStatus
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return nil, err
	}
	return &s, nil
}

// tinytimeStatus is the firmware's /status document (FoxDen/tinytime,
// src/status.c). Ages are seconds before the response; nil if never.
type tinytimeStatus struct {
	Version string  `json:"version"`
	Uptime  float64 `json:"uptime_s"`
	Clock   struct {
		Locked          bool    `json:"locked"`
		PPSPresent      bool    `json:"pps_present"`
		OffsetNS        float64 `json:"offset_ns"`
		FreqPPB         float64 `json:"freq_ppb"`
		DriftPPB        float64 `json:"drift_ppb"`
		GoodSamples     int     `json:"good_samples"`
		LockSamples     int     `json:"lock_samples"`
		LockThresholdNS float64 `json:"lock_threshold_ns"`
		Steps           int     `json:"steps"`
	} `json:"clock"`
	Sources   []tinytimeSource `json:"sources"`
	HistoryNS []float64        `json:"history_ns"`
	GNSS      struct {
		Fix  bool `json:"fix"`
		Used int  `json:"used"`
		DOP  *struct {
			Age *float64 `json:"age_s"`
			G   float64  `json:"g"`
			P   float64  `json:"p"`
			T   float64  `json:"t"`
			V   float64  `json:"v"`
			H   float64  `json:"h"`
		} `json:"dop"`
		Clock *struct {
			Age            *float64 `json:"age_s"`
			BiasNS         float64  `json:"bias_ns"`
			DriftNSPerS    float64  `json:"drift_ns_per_s"`
			TimeAccuracyNS float64  `json:"time_accuracy_ns"`
			FreqAccuracy   float64  `json:"freq_accuracy_ps_per_s"`
		} `json:"clock"`
		Timepulse *struct {
			Age    *float64 `json:"age_s"`
			QErrPS float64  `json:"qerr_ps"`
		} `json:"timepulse"`
		Hardware *struct {
			Age          *float64 `json:"age_s"`
			Antenna      string   `json:"antenna"`
			AntennaPower string   `json:"antenna_power"`
			Jamming      string   `json:"jamming"`
			JamIndicator int      `json:"jamming_indicator"`
			Noise        int      `json:"noise_per_ms"`
			AGC          int      `json:"agc"`
		} `json:"hardware"`
		Survey *struct {
			Age             *float64 `json:"age_s"`
			Active          bool     `json:"active"`
			Valid           bool     `json:"valid"`
			Duration        float64  `json:"duration_s"`
			Observations    int      `json:"observations"`
			MeanVarianceMM2 float64  `json:"mean_variance_mm2"`
		} `json:"survey"`
		Leap *struct {
			Age         *float64 `json:"age_s"`
			Valid       bool     `json:"valid"`
			Current     int      `json:"current"`
			EventValid  bool     `json:"event_valid"`
			Change      int      `json:"change"`
			TimeToEvent float64  `json:"time_to_event_s"`
		} `json:"leap"`
		SatellitesAge *float64      `json:"satellites_age_s"`
		Satellites    []tinytimeSat `json:"satellites"`
	} `json:"gnss"`
	NTP struct {
		MaxClients int `json:"max_clients"`
		Clients    []struct {
			Addr     string   `json:"addr"`
			Version  int      `json:"version"`
			Poll     int      `json:"poll"`
			Requests int      `json:"requests"`
			Dropped  int      `json:"dropped"`
			First    *float64 `json:"first_s"`
			Last     *float64 `json:"last_s"`
		} `json:"clients"`
	} `json:"ntp"`
	PTP struct {
		Running          bool           `json:"running"`
		Priority2        *int           `json:"priority2"`
		TimeSource       *int           `json:"time_source"`
		SyncIntervalMS   float64        `json:"sync_interval_ms"`
		AnnounceInterval float64        `json:"announce_interval_ms"`
		VLAN             int            `json:"vlan"`
		Clients          []tinytimePeer `json:"clients"`
		Masters          []tinytimePeer `json:"masters"`
	} `json:"ptp"`
}

type tinytimeSource struct {
	Name     string   `json:"name"`
	Reach    int      `json:"reach"`
	Last     *float64 `json:"last_s"`
	Samples  int      `json:"samples"`
	LastNS   float64  `json:"last_ns"`
	MeanNS   float64  `json:"mean_ns"`
	StddevNS float64  `json:"stddev_ns"`
	RMSNS    float64  `json:"rms_ns"`
	MinNS    float64  `json:"min_ns"`
	MaxNS    float64  `json:"max_ns"`
}

type tinytimeSat struct {
	GNSS    string   `json:"gnss"`
	SV      int      `json:"sv"`
	CNo     float64  `json:"cno"`
	Elev    *int     `json:"elev"`
	Azim    *int     `json:"azim"`
	Used    bool     `json:"used"`
	Quality int      `json:"quality"`
	Health  int      `json:"health"`
	PRResM  *float64 `json:"pr_res_m"`
}

type tinytimePeer struct {
	Identity  string   `json:"identity"`
	Port      int      `json:"port"`
	DelayReqs int      `json:"delay_reqs"`
	Announces int      `json:"announces"`
	Last      *float64 `json:"last_s"`
}

func (s *tinytimeStatus) source(name string) *tinytimeSource {
	for i := range s.Sources {
		if s.Sources[i].Name == name {
			return &s.Sources[i]
		}
	}
	return nil
}

// GGA fix quality (NMEA 0183).
var ggaFixQuality = map[float64]string{
	0: "invalid", 1: "GPS", 2: "DGPS", 3: "PPS", 4: "RTK fixed", 5: "RTK float", 6: "dead reckoning", 7: "manual", 8: "simulated",
}

// gnssPrefix is the usual one-letter system prefix for satellite ids.
var gnssPrefix = map[string]string{
	"GPS": "G", "SBAS": "S", "Galileo": "E", "BeiDou": "C", "IMES": "I", "QZSS": "J", "GLONASS": "R", "NavIC": "N",
}

// u-blox UBX-NAV-SAT signal quality.
var ubxSignalQuality = map[int]string{
	0: "no signal", 1: "searching", 2: "acquired", 3: "unusable", 4: "code locked",
	5: "code and carrier locked", 6: "code and carrier locked", 7: "code and carrier locked",
}

var ubxHealth = map[int]string{0: "unknown", 1: "healthy", 2: "unhealthy"}

// IEEE 1588 clockClass, with the telecom profiles' (G.8275) holdover classes.
var ptpClockClasses = map[int]string{
	6:   "locked to primary reference",
	7:   "holdover, in spec",
	13:  "locked to application-specific time",
	14:  "application-specific holdover, in spec",
	52:  "degraded (A)",
	58:  "application-specific, degraded (A)",
	135: "boundary clock holdover, in spec",
	140: "holdover, category 1",
	150: "holdover, category 2",
	160: "holdover, category 3",
	165: "boundary clock holdover, out of spec",
	187: "degraded (B)",
	193: "application-specific, degraded (B)",
	248: "default",
	255: "slave-only",
}

// IEEE 1588 clockAccuracy: how close to the timescale the clock is.
var ptpClockAccuracies = map[int]string{
	0x17: "within 1 ps", 0x18: "within 2.5 ps", 0x19: "within 10 ps", 0x1A: "within 25 ps",
	0x1B: "within 100 ps", 0x1C: "within 250 ps", 0x1D: "within 1 ns", 0x1E: "within 2.5 ns",
	0x1F: "within 10 ns", 0x20: "within 25 ns", 0x21: "within 100 ns", 0x22: "within 250 ns",
	0x23: "within 1 µs", 0x24: "within 2.5 µs", 0x25: "within 10 µs", 0x26: "within 25 µs",
	0x27: "within 100 µs", 0x28: "within 250 µs", 0x29: "within 1 ms", 0x2A: "within 2.5 ms",
	0x2B: "within 10 ms", 0x2C: "within 25 ms", 0x2D: "within 100 ms", 0x2E: "within 250 ms",
	0x2F: "within 1 s", 0x30: "within 10 s", 0x31: "worse than 10 s", 0xFE: "unknown",
}

// IEEE 1588 timeSource.
var ptpTimeSources = map[int]string{
	0x10: "atomic clock", 0x20: "GNSS", 0x30: "terrestrial radio", 0x39: "serial time code", 0x40: "PTP",
	0x50: "NTP", 0x60: "hand set", 0x90: "other", 0xA0: "internal oscillator",
}

// tinytimeState builds the device's state from one scrape and, if the
// firmware has it, its /status. Whatever neither has is left out.
func tinytimeState(m promtext.Metrics, s *tinytimeStatus, counters *baseline) rack.State {
	st := rack.State{Status: rack.StatusOK}
	b := &tinytimeBuild{m: m, s: s, counters: counters, leds: map[string]*rack.Slot{}}
	b.led = tinytimeLEDs()
	for i := range b.led.Slots {
		b.leds[b.led.Slots[i].ID] = &b.led.Slots[i]
	}

	sections := []rack.Section{b.system(), b.gnss()}
	if s != nil {
		sections = append(sections, b.sources())
	}
	sections = append(sections, b.clock(), b.ntp())
	if s != nil {
		sections = append(sections, b.ntpClients())
	}
	sections = append(sections, b.ptp())
	if s != nil {
		sections = append(sections, b.ptpPeers())
	}

	for _, sec := range sections {
		if len(sec.Rows) == 0 {
			continue
		}
		st.Sections = append(st.Sections, sec)
		for _, r := range sec.Rows {
			st.Status = rack.Worst(st.Status, r.Status)
		}
	}
	st.Faceplate = []rack.Group{b.led}
	if len(b.sats.Slots) > 0 {
		st.Faceplate = append(st.Faceplate, b.sats)
	}
	st.Summary = strings.Join(b.summary, " · ")
	return st
}

type tinytimeBuild struct {
	m       promtext.Metrics
	s       *tinytimeStatus
	led     rack.Group
	leds    map[string]*rack.Slot
	sats    rack.Group
	summary []string

	counters *baseline
}

func (b *tinytimeBuild) system() rack.Section {
	sys := rack.Section{Title: "System"}
	if info := b.m.Find("tinytime_build_info", nil); len(info) > 0 {
		sys.Add("Firmware", info[0].Labels["version"])
	}
	if v, ok := b.m.Value("tinytime_uptime_seconds", nil); ok {
		sys.Add("Uptime", formatDuration(time.Duration(v)*time.Second))
	}
	if v, ok := b.m.Value("tinytime_free_heap_bytes", nil); ok {
		sys.Add("Free heap", formatBytes(v))
	}
	return sys
}

// age turns a /status age into a duration; ok is false if never.
func age(v *float64) (time.Duration, bool) {
	if v == nil {
		return 0, false
	}
	return time.Duration(*v * float64(time.Second)), true
}

func ago(v *float64) string {
	d, ok := age(v)
	if !ok {
		return "never"
	}
	return formatDuration(d) + " ago"
}

// fresh says if a polled part of the receiver's detail is recent.
func fresh(v *float64) bool {
	d, ok := age(v)
	return ok && d < gnssStale
}

func (b *tinytimeBuild) gnss() rack.Section {
	m, s := b.m, b.s
	gps := b.leds["gps"]
	gnss := rack.Section{Title: "GNSS"}
	if fix, ok := m.Value("tinytime_gps_fix", nil); ok {
		st, text := rack.StatusOK, "valid"
		if fix != 1 {
			st, text = rack.StatusCrit, "no fix"
		}
		if q, ok := m.Value("tinytime_gps_fix_quality", nil); ok && fix == 1 {
			text += ", " + enumText(ggaFixQuality, q)
		}
		gnss.AddStatus("Fix", text, st)
		gps.Status = st
	}

	var sats []tinytimeSat
	haveSats := s != nil && fresh(s.GNSS.SatellitesAge)
	if haveSats {
		sats = s.GNSS.Satellites
	}
	if used, ok := m.Value("tinytime_gps_satellites", nil); ok {
		st := rack.StatusOK
		switch {
		case used == 0:
			st = rack.StatusCrit
		case used < 3:
			st = rack.StatusWarn
		}
		if haveSats {
			gnss.AddStatus("Satellites", fmt.Sprintf("%.0f used / %d visible", used, len(sats)), st)
			b.summary = append(b.summary, fmt.Sprintf("%.0f/%d sats", used, len(sats)))
		} else {
			gnss.AddStatus("Satellites used", formatFloat(used, ""), st)
			b.summary = append(b.summary, fmt.Sprintf("%.0f sats", used))
		}
		gps.Status = rack.Worst(gps.Status, st)
		gps.Value = fmt.Sprintf("%.0f sats", used)
	}
	if s != nil && !haveSats {
		gnss.AddStatus("Receiver detail", "no UBX replies, last "+ago(s.GNSS.SatellitesAge), rack.StatusWarn)
	}
	if haveSats {
		b.satellites(&gnss, sats)
	}

	if s != nil && s.GNSS.DOP != nil && fresh(s.GNSS.DOP.Age) {
		d := s.GNSS.DOP
		for _, v := range []struct {
			k string
			v float64
		}{{"GDOP", d.G}, {"PDOP", d.P}, {"HDOP", d.H}, {"VDOP", d.V}, {"TDOP", d.T}} {
			// u-blox reports 99.99, "unknown", for what it can't compute.
			if v.v < 99.9 {
				gnss.Add(v.k, strconv.FormatFloat(v.v, 'f', 2, 64))
			}
		}
	} else if v, ok := m.Value("tinytime_gps_hdop", nil); ok && v < 99.9 {
		gnss.Add("HDOP", strconv.FormatFloat(v, 'f', 2, 64))
	}

	if s != nil {
		b.receiver(&gnss)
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
	return gnss
}

// receiver adds the u-blox receiver's own view: time accuracy, PPS
// quantization error, antenna and jamming, survey-in, leap seconds.
func (b *tinytimeBuild) receiver(gnss *rack.Section) {
	g := &b.s.GNSS
	gps := b.leds["gps"]
	if c := g.Clock; c != nil && fresh(c.Age) {
		acc := c.TimeAccuracyNS / 1e9
		st := rack.StatusOK
		switch {
		case acc >= phcOffsetCrit:
			st = rack.StatusCrit
		case acc >= phcOffsetWarn:
			st = rack.StatusWarn
		}
		gnss.AddStatus("Time accuracy estimate", formatSeconds(acc), st)
		gps.Status = rack.Worst(gps.Status, st)
		gnss.Add("Receiver clock", fmt.Sprintf("bias %s · drift %s", formatSeconds(c.BiasNS/1e9), formatPPM(c.DriftNSPerS/1e3)))
	}
	if tp := g.Timepulse; tp != nil && fresh(tp.Age) {
		gnss.Add("PPS quantization error", formatSeconds(tp.QErrPS/1e12))
	}
	if hw := g.Hardware; hw != nil && fresh(hw.Age) {
		st := rack.StatusOK
		switch hw.Antenna {
		case "short":
			st = rack.StatusCrit
		case "open":
			st = rack.StatusWarn
		}
		gnss.AddStatus("Antenna", fmt.Sprintf("%s, power %s", hw.Antenna, hw.AntennaPower), st)
		gps.Status = rack.Worst(gps.Status, st)
		st = rack.StatusOK
		switch hw.Jamming {
		case "warning":
			st = rack.StatusWarn
		case "critical":
			st = rack.StatusCrit
		}
		gnss.AddStatus("Jamming", fmt.Sprintf("%s · indicator %d/255", hw.Jamming, hw.JamIndicator), st)
		gps.Status = rack.Worst(gps.Status, st)
		gnss.Add("Noise · AGC", fmt.Sprintf("%d · %.0f%%", hw.Noise, float64(hw.AGC)/8191*100))
	}
	if sv := g.Survey; sv != nil && fresh(sv.Age) {
		dur := formatDuration(time.Duration(sv.Duration) * time.Second)
		acc := fmt.Sprintf("±%.2f m", math.Sqrt(sv.MeanVarianceMM2)/1000)
		switch {
		case sv.Active:
			gnss.AddStatus("Survey-in", fmt.Sprintf("running for %s, %s", dur, acc), rack.StatusWarn)
		case sv.Valid:
			gnss.AddStatus("Survey-in", fmt.Sprintf("done after %s, %s", dur, acc), rack.StatusOK)
		default:
			gnss.Add("Survey-in", "not used")
		}
	}
	if ls := g.Leap; ls != nil && fresh(ls.Age) && ls.Valid {
		text := fmt.Sprintf("%d s", ls.Current)
		if ls.EventValid && ls.Change != 0 {
			text += fmt.Sprintf(", %+d s in %s", ls.Change, formatDuration(time.Duration(ls.TimeToEvent)*time.Second))
		}
		gnss.Add("GPS leap seconds", text)
	}
}

// satellites adds per-constellation counts and fills the satellite meters:
// one per tracked satellite, used ones first, strongest first.
func (b *tinytimeBuild) satellites(gnss *rack.Section, sats []tinytimeSat) {
	type count struct{ used, visible int }
	byGNSS := map[string]*count{}
	for _, sat := range sats {
		if byGNSS[sat.GNSS] == nil {
			byGNSS[sat.GNSS] = &count{}
		}
		byGNSS[sat.GNSS].visible++
		if sat.Used {
			byGNSS[sat.GNSS].used++
		}
	}
	names := make([]string, 0, len(byGNSS))
	for g := range byGNSS {
		names = append(names, g)
	}
	sort.Strings(names)
	for _, g := range names {
		c := byGNSS[g]
		gnss.Add(g, fmt.Sprintf("%d used / %d visible", c.used, c.visible))
	}

	sorted := append([]tinytimeSat(nil), sats...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Used != sorted[j].Used {
			return sorted[i].Used
		}
		if sorted[i].CNo != sorted[j].CNo {
			return sorted[i].CNo > sorted[j].CNo
		}
		if sorted[i].GNSS != sorted[j].GNSS {
			return sorted[i].GNSS < sorted[j].GNSS
		}
		return sorted[i].SV < sorted[j].SV
	})
	b.sats = rack.Group{ID: "satellites", Kind: rack.KindMeter, Label: "Satellite signal", Internal: true}
	var sum float64
	var n int
	for _, sat := range sorted {
		if sat.CNo <= 0 {
			// In view but not tracked: counted above, nothing to draw.
			continue
		}
		prefix := gnssPrefix[sat.GNSS]
		if prefix == "" {
			prefix = sat.GNSS
		}
		detail := rack.Section{Title: fmt.Sprintf("%s %d", sat.GNSS, sat.SV)}
		detail.Add("Signal", formatFloat(sat.CNo, " dB-Hz"))
		if sat.Elev != nil && sat.Azim != nil {
			detail.Add("Elevation", fmt.Sprintf("%d°", *sat.Elev))
			detail.Add("Azimuth", fmt.Sprintf("%d°", *sat.Azim))
		}
		detail.Add("Used", map[bool]string{true: "yes", false: "no"}[sat.Used])
		detail.Add("Quality", enumText(ubxSignalQuality, sat.Quality))
		health := rack.StatusOK
		if sat.Health == 2 {
			health = rack.StatusWarn
		}
		detail.AddStatus("Health", enumText(ubxHealth, sat.Health), health)
		if sat.Used && sat.PRResM != nil {
			detail.Add("Residual", fmt.Sprintf("%.1f m", *sat.PRResM))
		}
		slot := rack.Slot{
			ID:       fmt.Sprintf("%s-%d", sat.GNSS, sat.SV),
			Label:    fmt.Sprintf("%s%d", prefix, sat.SV),
			Value:    formatFloat(sat.CNo, " dB-Hz"),
			Percent:  rack.Percent(math.Min(100, sat.CNo/50*100)),
			Status:   rack.StatusOff,
			Sections: []rack.Section{detail},
		}
		if sat.Used {
			slot.Status = rack.StatusOK
			sum += sat.CNo
			n++
		}
		b.sats.Slots = append(b.sats.Slots, slot)
	}
	if n > 0 {
		gnss.Add("Mean signal (used)", fmt.Sprintf("%.1f dB-Hz", sum/float64(n)))
	}
	b.sats.Rows = (len(b.sats.Slots) + 1) / 2
}

// sources lists PPS and NMEA the way chrony's sources and sourcestats did on
// ntpi: state, last sample, spread over the window, reach in octal.
func (b *tinytimeBuild) sources() rack.Section {
	s := b.s
	sec := rack.Section{Title: "Time sources"}
	if pps := s.source("PPS"); pps != nil {
		st, state := rack.StatusOK, "selected"
		switch {
		case pps.Reach == 0:
			st, state = rack.StatusCrit, "unreachable"
		case !s.Clock.Locked:
			st, state = rack.StatusWarn, fmt.Sprintf("locking (%d/%d samples within %s)",
				s.Clock.GoodSamples, s.Clock.LockSamples, formatSeconds(s.Clock.LockThresholdNS/1e9))
		}
		parts := []string{state}
		if pps.Samples > 0 {
			parts = append(parts, "offset "+formatSeconds(pps.LastNS/1e9), "σ "+formatSeconds(pps.StddevNS/1e9))
		}
		parts = append(parts, "reach "+strconv.FormatInt(int64(pps.Reach), 8), "last "+ago(pps.Last))
		sec.AddStatus("PPS (refclock)", strings.Join(parts, " · "), st)
		if pps.Samples > 0 {
			sec.Add("PPS statistics", fmt.Sprintf("%d samples · mean %s · RMS %s · range %s to %s",
				pps.Samples, formatSeconds(pps.MeanNS/1e9), formatSeconds(pps.RMSNS/1e9),
				formatSeconds(pps.MinNS/1e9), formatSeconds(pps.MaxNS/1e9)))
		}
	}
	if nmea := s.source("NMEA"); nmea != nil {
		st, state := rack.StatusOK, "labels PPS"
		if nmea.Reach == 0 {
			st, state = rack.StatusCrit, "unreachable"
		}
		parts := []string{state}
		if nmea.Samples > 0 {
			parts = append(parts, fmt.Sprintf("delay %s ±%s", formatSeconds(nmea.MeanNS/1e9), formatSeconds(nmea.StddevNS/1e9)))
		}
		parts = append(parts, "reach "+strconv.FormatInt(int64(nmea.Reach), 8), "last "+ago(nmea.Last))
		sec.AddStatus("NMEA (refclock)", strings.Join(parts, " · "), st)
	}
	return sec
}

func (b *tinytimeBuild) clock() rack.Section {
	m, s := b.m, b.s
	clock := rack.Section{Title: "PTP clock"}
	if v, ok := m.Value("tinytime_pps_present", nil); ok {
		st, text := rack.StatusOK, "present"
		if v != 1 {
			st, text = rack.StatusCrit, "missing"
		}
		clock.AddStatus("PPS", text, st)
		b.leds["pps"].Status = st
	}
	if v, ok := m.Value("tinytime_pps_reach", nil); ok {
		b.leds["pps"].Value = "reach " + strconv.FormatInt(int64(v), 8)
	}
	if v, ok := m.Value("tinytime_locked", nil); ok {
		st, text := rack.StatusOK, "locked"
		if v != 1 {
			st, text = rack.StatusCrit, "unlocked"
		}
		clock.AddStatus("Locked to GPS", text, st)
		b.leds["lock"].Status = st
	}
	if off, ok := m.Value("tinytime_offset_seconds", nil); ok {
		st := rack.StatusOK
		switch a := math.Abs(off); {
		case a >= phcOffsetCrit:
			st = rack.StatusCrit
		case a >= phcOffsetWarn:
			st = rack.StatusWarn
		}
		clock.AddStatus("Offset at last PPS", formatSeconds(off), st)
		b.leds["lock"].Status = rack.Worst(b.leds["lock"].Status, st)
		b.leds["lock"].Value = formatSeconds(off)
		if rms, ok := m.Value("tinytime_offset_rms_seconds", nil); ok {
			b.summary = append(b.summary, "±"+formatSeconds(rms))
		} else {
			b.summary = append(b.summary, formatSeconds(off))
		}
	}
	if v, ok := m.Value("tinytime_offset_rms_seconds", nil); ok {
		n, _ := m.Value("tinytime_offset_window_samples", nil)
		clock.Add("RMS offset", fmt.Sprintf("%s over %.0f s", formatSeconds(v), n))
	}
	if v, ok := m.Value("tinytime_offset_stddev_seconds", nil); ok {
		clock.Add("Offset std dev", formatSeconds(v))
	}
	if s != nil && len(s.HistoryNS) > 1 {
		clock.Add("Recent offsets", offsetSpark(s.HistoryNS))
	}
	if v, ok := m.Value("tinytime_frequency_ppb", nil); ok {
		clock.Add("Frequency correction", formatPPM(v/1e3))
	}
	if v, ok := m.Value("tinytime_servo_drift_ppb", nil); ok {
		clock.Add("Oscillator error estimate", formatPPM(math.Round(v)/1e3))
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
	return clock
}

// offsetSpark draws the last 32 offsets as a text sparkline, with its range.
func offsetSpark(ns []float64) string {
	bars := []rune("▁▂▃▄▅▆▇█")
	tail := ns
	if len(tail) > 32 {
		tail = tail[len(tail)-32:]
	}
	lo, hi := tail[0], tail[0]
	for _, v := range tail {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	var sb strings.Builder
	for _, v := range tail {
		i := 0
		if hi > lo {
			i = int(math.Round((v - lo) / (hi - lo) * float64(len(bars)-1)))
		}
		sb.WriteRune(bars[i])
	}
	return fmt.Sprintf("%s %s to %s", sb.String(), formatSeconds(lo/1e9), formatSeconds(hi/1e9))
}

func (b *tinytimeBuild) ntp() rack.Section {
	ntp := rack.Section{Title: "NTP"}
	for _, c := range []struct{ metric, key string }{
		{"tinytime_ntp_clients", "Active clients"},
		{"tinytime_ntp_requests_total", "Requests"},
		{"tinytime_ntp_replies_total", "Replies"},
		{"tinytime_ntp_dropped_unsynced_total", "Dropped while unlocked"},
		{"tinytime_ntp_malformed_total", "Malformed"},
	} {
		if v, ok := b.m.Value(c.metric, nil); ok {
			ntp.Add(c.key, formatFloat(v, ""))
		}
	}
	return ntp
}

// ntpClients lists the clients, most recent first, like chronyc clients.
func (b *tinytimeBuild) ntpClients() rack.Section {
	sec := rack.Section{Title: "NTP clients"}
	for _, c := range b.s.NTP.Clients {
		parts := []string{fmt.Sprintf("v%d", c.Version), plural(c.Requests, "request")}
		first, okF := age(c.First)
		last, okL := age(c.Last)
		if okF && okL && c.Requests > 1 {
			parts = append(parts, "every "+formatDuration((first-last)/time.Duration(c.Requests-1)))
		}
		if c.Dropped > 0 {
			parts = append(parts, fmt.Sprintf("%d dropped", c.Dropped))
		}
		parts = append(parts, "last "+ago(c.Last))
		st := rack.StatusOK
		if !okL || last > ntpIdle {
			st = rack.StatusOff
		}
		addr := c.Addr
		if a, err := netip.ParseAddr(addr); err == nil {
			addr = a.String() // the firmware prints IPv6 uppercase and unshortened
		}
		sec.AddStatus(addr, strings.Join(parts, " · "), st)
	}
	return sec
}

func (b *tinytimeBuild) ptp() rack.Section {
	m, s := b.m, b.s
	ptp := rack.Section{Title: "PTP"}
	if v, ok := m.Value("tinytime_ptp_running", nil); ok {
		// The grandmaster starts at the first lock, so it's only missing
		// for a reason of its own once the clock is locked.
		locked, _ := m.Value("tinytime_locked", nil)
		st, text := rack.StatusOK, "yes"
		switch {
		case v == 1:
		case locked == 1:
			st, text = rack.StatusCrit, "no"
		default:
			st, text = rack.StatusWarn, "no, waiting for lock"
		}
		ptp.AddStatus("Grandmaster running", text, st)
		b.leds["ptp"].Status = st
	}
	if v, ok := m.Value("tinytime_ptp_clients", nil); ok {
		ptp.Add("Active clients", formatFloat(v, ""))
		if v == 1 {
			b.leds["ptp"].Value = "1 client"
		} else {
			b.leds["ptp"].Value = fmt.Sprintf("%.0f clients", v)
		}
	}
	if v, ok := m.Value("tinytime_ptp_clock_class", nil); ok {
		ptp.Add("Clock class", fmt.Sprintf("%.0f, %s", v, enumText(ptpClockClasses, int(v))))
	}
	if v, ok := m.Value("tinytime_ptp_clock_accuracy", nil); ok {
		ptp.Add("Clock accuracy", enumText(ptpClockAccuracies, int(v)))
	}
	if s != nil && s.PTP.TimeSource != nil {
		ptp.Add("Time source", enumText(ptpTimeSources, *s.PTP.TimeSource))
	}
	if v, ok := m.Value("tinytime_ptp_priority1", nil); ok {
		key, text := "Priority 1", formatFloat(v, "")
		if s != nil && s.PTP.Priority2 != nil {
			key, text = "Priority 1 / 2", fmt.Sprintf("%s / %d", text, *s.PTP.Priority2)
		}
		ptp.Add(key, text)
	}
	if v, ok := m.Value("tinytime_ptp_domain_number", nil); ok {
		text := formatFloat(v, "")
		if s != nil && s.PTP.VLAN != 0 {
			text += fmt.Sprintf(", Layer 2 on VLAN %d", s.PTP.VLAN)
		}
		ptp.Add("Domain", text)
	}
	if v, ok := m.Value("tinytime_ptp_utc_offset_seconds", nil); ok {
		ptp.Add("UTC offset", formatFloat(v, " s"))
	}
	if s != nil && s.PTP.SyncIntervalMS > 0 {
		ptp.Add("Intervals", fmt.Sprintf("sync %s · announce %s",
			formatSeconds(s.PTP.SyncIntervalMS/1e3), formatSeconds(s.PTP.AnnounceInterval/1e3)))
	}
	tx := func(t string) float64 {
		v, _ := m.Value("tinytime_ptp_tx_messages_total", map[string]string{"type": t})
		return v
	}
	if _, ok := m.Value("tinytime_ptp_tx_messages_total", map[string]string{"type": "Sync"}); ok {
		ptp.Add("Sent", fmt.Sprintf("%.0f syncs · %.0f follow-ups · %.0f announces · %.0f delay responses",
			tx("Sync"), tx("Follow_Up"), tx("Announce"), tx("Delay_Resp")))
	}
	if v, ok := m.Value("tinytime_ptp_rx_messages_total", map[string]string{"type": "Delay_Req"}); ok {
		ptp.Add("Delay requests received", formatFloat(v, ""))
	}
	// Lifetime counts: a past blip is normal, so only a recent rise warns.
	for _, c := range []struct {
		metric, label string
		hideZero      bool
	}{
		{"tinytime_ptp_tx_errors_total", "Send errors", false},
		{"tinytime_ptp_restarts_total", "ptpd restarts", true},
	} {
		v, ok := m.Value(c.metric, nil)
		if !ok {
			continue
		}
		st, text := rack.StatusOK, formatFloat(v, "")
		if grew := b.counters.growth(c.metric, v); grew > 0 {
			st = rack.StatusWarn
			text += fmt.Sprintf(" (+%s recently)", formatFloat(grew, ""))
		}
		if c.hideZero && v == 0 {
			continue
		}
		ptp.AddStatus(c.label, text, st)
	}
	return ptp
}

// ptpPeers lists the PTP clients by port identity, and any other clock
// announcing in the domain. With BMCA off tinytime keeps announcing beside
// it, and the clients choose between them.
func (b *tinytimeBuild) ptpPeers() rack.Section {
	sec := rack.Section{Title: "PTP clients"}
	idle := func(v *float64) rack.Status {
		if d, ok := age(v); !ok || d > ptpIdle {
			return rack.StatusOff
		}
		return rack.StatusOK
	}
	for _, c := range b.s.PTP.Clients {
		sec.AddStatus(fmt.Sprintf("%s-%d", c.Identity, c.Port),
			plural(c.DelayReqs, "delay request")+" · last "+ago(c.Last), idle(c.Last))
	}
	for _, gm := range b.s.PTP.Masters {
		sec.AddStatus(fmt.Sprintf("Grandmaster %s-%d", gm.Identity, gm.Port),
			fmt.Sprintf("%d announces · last %s", gm.Announces, ago(gm.Last)), idle(gm.Last))
	}
	return sec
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
