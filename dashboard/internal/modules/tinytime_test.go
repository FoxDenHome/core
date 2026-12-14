package modules

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/FoxDenHome/core/dashboard/internal/promtext"
	"github.com/FoxDenHome/core/dashboard/internal/rack"
)

func rowsOf(st rack.State, title string) map[string]rack.Row {
	out := map[string]rack.Row{}
	for _, sec := range st.Sections {
		if sec.Title == title {
			for _, r := range sec.Rows {
				out[r.Key] = r
			}
		}
	}
	return out
}

func loadTinytime(t *testing.T) promtext.Metrics {
	return loadTinytimeProm(t, "testdata/tinytime.prom")
}

func loadTinytimeProm(t *testing.T, path string) promtext.Metrics {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, err := promtext.Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTinytimeState(t *testing.T) {
	st := tinytimeState(loadTinytime(t), nil, &baseline{})
	if st.Status != rack.StatusOK {
		t.Errorf("status = %s", st.Status)
	}
	if st.Summary != "12 sats · -17 ns" {
		t.Errorf("summary = %q", st.Summary)
	}

	if r := rowsOf(st, "System")["Firmware"]; r.Value != "447a36452b2c" {
		t.Errorf("firmware = %+v", r)
	}

	gnss := rowsOf(st, "GNSS")
	if r := gnss["Fix"]; r.Value != "valid, GPS" || r.Status != rack.StatusOK {
		t.Errorf("fix = %+v", r)
	}
	if r := gnss["Satellites used"]; r.Value != "12" {
		t.Errorf("satellites = %+v", r)
	}
	// 99.99 is u-blox's "unknown" in time mode.
	if r, ok := gnss["HDOP"]; ok {
		t.Errorf("HDOP shown: %+v", r)
	}

	clock := rowsOf(st, "PTP clock")
	if r := clock["Offset at last PPS"]; r.Value != "-17 ns" || r.Status != rack.StatusOK {
		t.Errorf("offset = %+v", r)
	}
	if r := clock["Frequency correction"]; r.Value != "28.337 ppm" {
		t.Errorf("frequency = %+v", r)
	}
	if r := clock["Locked to GPS"]; r.Value != "locked" {
		t.Errorf("lock = %+v", r)
	}

	if r := rowsOf(st, "PTP")["Grandmaster running"]; r.Value != "yes" || r.Status != rack.StatusOK {
		t.Errorf("PTP = %+v", r)
	}

	if len(st.Faceplate) != 1 || st.Faceplate[0].ID != "timing" {
		t.Fatalf("faceplate = %+v", st.Faceplate)
	}
	for _, s := range st.Faceplate[0].Slots {
		if s.Status != rack.StatusOK {
			t.Errorf("LED %s = %s", s.Label, s.Status)
		}
	}
}

func TestTinytimeUnlocked(t *testing.T) {
	m := loadTinytime(t)
	for name, v := range map[string]float64{
		"tinytime_pps_present": 0,
		"tinytime_locked":      0,
		"tinytime_ptp_running": 0,
	} {
		m[name][0].Value = v
	}
	st := tinytimeState(m, nil, &baseline{})
	if st.Status != rack.StatusCrit {
		t.Errorf("status = %s", st.Status)
	}
	// Not running before the first lock is expected, so only a warning.
	if r := rowsOf(st, "PTP")["Grandmaster running"]; r.Status != rack.StatusWarn {
		t.Errorf("PTP = %+v", r)
	}
}

// loadTinytimeStatus is firmware with /status: its metrics and its JSON,
// both from the same (host-built) firmware.
func loadTinytimeStatus(t *testing.T) (promtext.Metrics, *tinytimeStatus) {
	t.Helper()
	m := loadTinytimeProm(t, "testdata/tinytime-status.prom")
	raw, err := os.ReadFile("testdata/tinytime-status.json")
	if err != nil {
		t.Fatal(err)
	}
	var s tinytimeStatus
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return m, &s
}

func TestTinytimeStatusDetail(t *testing.T) {
	m, s := loadTinytimeStatus(t)
	st := tinytimeState(m, s, &baseline{})
	if st.Status != rack.StatusOK {
		for _, sec := range st.Sections {
			for _, r := range sec.Rows {
				if r.Status != "" && r.Status != rack.StatusOK && r.Status != rack.StatusOff {
					t.Logf("%s / %s: %s (%s)", sec.Title, r.Key, r.Value, r.Status)
				}
			}
		}
		t.Errorf("status = %s", st.Status)
	}
	if st.Summary != "12/18 sats · ±35 ns" {
		t.Errorf("summary = %q", st.Summary)
	}

	gnss := rowsOf(st, "GNSS")
	for k, want := range map[string]string{
		"Satellites":             "12 used / 18 visible",
		"GPS":                    "7 used / 9 visible",
		"GLONASS":                "2 used / 4 visible",
		"SBAS":                   "0 used / 2 visible",
		"TDOP":                   "0.78",
		"Time accuracy estimate": "11 ns",
		"PPS quantization error": "-4 ns",
		"Antenna":                "ok, power on",
		"Survey-in":              "done after 1d 0h, ±1.35 m",
		"GPS leap seconds":       "18 s",
	} {
		if r := gnss[k]; r.Value != want {
			t.Errorf("GNSS %s = %q, want %q", k, r.Value, want)
		}
	}

	src := rowsOf(st, "Time sources")
	if r := src["PPS (refclock)"]; r.Status != rack.StatusOK || !strings.HasPrefix(r.Value, "selected · offset -19 ns · σ 34 ns · reach 377") {
		t.Errorf("PPS = %+v", r)
	}
	if r := src["NMEA (refclock)"]; r.Status != rack.StatusOK || !strings.Contains(r.Value, "delay 401.88 ms ±1.21 ms") {
		t.Errorf("NMEA = %+v", r)
	}

	clients := rowsOf(st, "NTP clients")
	if r := clients["10.2.1.2"]; r.Status != rack.StatusOK || r.Value != "v4 · 77 requests · every 1m · last 12s ago" {
		t.Errorf("NTP client = %+v", r)
	}
	if r := clients["10.1.0.1"]; r.Status != rack.StatusOff || !strings.Contains(r.Value, "2 dropped") {
		t.Errorf("idle NTP client = %+v", r)
	}
	if _, ok := clients["fd2c:f4cb:63be:1::1"]; !ok {
		t.Errorf("IPv6 client missing: %+v", clients)
	}

	if r := rowsOf(st, "PTP clients")["7cc255.fffe.123456-1"]; r.Status != rack.StatusOK || !strings.HasPrefix(r.Value, "4880 delay requests") {
		t.Errorf("PTP client = %+v", rowsOf(st, "PTP clients"))
	}
	ptp := rowsOf(st, "PTP")
	if r := ptp["Clock class"]; r.Value != "6, locked to primary reference" {
		t.Errorf("clock class = %+v", r)
	}
	if r := ptp["Time source"]; r.Value != "GNSS" {
		t.Errorf("time source = %+v", r)
	}

	if len(st.Faceplate) != 2 || st.Faceplate[1].ID != "satellites" || !st.Faceplate[1].Internal {
		t.Fatalf("faceplate = %+v", st.Faceplate)
	}
	sats := st.Faceplate[1].Slots
	// 18 in view, 3 of them untracked.
	if len(sats) != 15 || sats[0].Label != "G12" || sats[0].Status != rack.StatusOK || sats[len(sats)-1].Status != rack.StatusOff {
		t.Errorf("satellite meters: %d, first %+v, last %+v", len(sats), sats[0], sats[len(sats)-1])
	}
	if led := st.FindSlot("pps"); led == nil || led.Value != "reach 377" {
		t.Errorf("PPS LED = %+v", led)
	}
}

func TestTinytimeStatusDegraded(t *testing.T) {
	m, s := loadTinytimeStatus(t)
	s.Clock.Locked = false
	s.Clock.GoodSamples = 3
	s.GNSS.Hardware.Antenna = "short"
	stale := 120.0
	s.GNSS.SatellitesAge = &stale
	st := tinytimeState(m, s, &baseline{})
	if st.Status != rack.StatusCrit {
		t.Errorf("status = %s", st.Status)
	}
	if r := rowsOf(st, "Time sources")["PPS (refclock)"]; r.Status != rack.StatusWarn || !strings.HasPrefix(r.Value, "locking (3/10 samples within 1.0 µs)") {
		t.Errorf("PPS = %+v", r)
	}
	if r := rowsOf(st, "GNSS")["Receiver detail"]; r.Status != rack.StatusWarn {
		t.Errorf("stale satellites = %+v", r)
	}
	if len(st.Faceplate) != 1 {
		t.Errorf("stale satellites still drawn")
	}
	if led := st.FindSlot("gps"); led.Status != rack.StatusCrit {
		t.Errorf("GPS LED = %+v", led)
	}
}

func TestOffsetSpark(t *testing.T) {
	if got := offsetSpark([]float64{-20, 0, 20}); got != "▁▅█ -20 ns to 20 ns" {
		t.Errorf("spark = %q", got)
	}
}

func TestFormatSeconds(t *testing.T) {
	for v, want := range map[float64]string{
		-4.3e-8:  "-43 ns",
		1.304e-6: "1.3 µs",
		0.0706:   "70.60 ms",
		2:        "2.000 s",
		0:        "0 s",
	} {
		if got := formatSeconds(v); got != want {
			t.Errorf("formatSeconds(%v) = %q, want %q", v, got, want)
		}
	}
}

func TestTinytimeSendErrors(t *testing.T) {
	m, s := loadTinytimeStatus(t)
	b := &baseline{settle: time.Hour}
	set := func(v float64) rack.Row {
		m["tinytime_ptp_tx_errors_total"][0].Value = v
		return rowsOf(tinytimeState(m, s, b), "PTP")["Send errors"]
	}
	// An old count at dashboard start is accepted.
	if r := set(1); r.Status != rack.StatusOK || r.Value != "1" {
		t.Errorf("baseline = %+v", r)
	}
	if r := set(2); r.Status != rack.StatusWarn || r.Value != "2 (+1 recently)" {
		t.Errorf("rise = %+v", r)
	}
}
