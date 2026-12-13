package modules

import (
	"os"
	"testing"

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
	t.Helper()
	f, err := os.Open("testdata/tinytime.prom")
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
	st := tinytimeState(loadTinytime(t))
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
	st := tinytimeState(m)
	if st.Status != rack.StatusCrit {
		t.Errorf("status = %s", st.Status)
	}
	// Not running before the first lock is expected, so only a warning.
	if r := rowsOf(st, "PTP")["Grandmaster running"]; r.Status != rack.StatusWarn {
		t.Errorf("PTP = %+v", r)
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
