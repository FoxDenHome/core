package gui

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/FoxDenHome/core/plscam360/internal/link2"
)

func TestModeTracker(t *testing.T) {
	t0 := time.Unix(1000, 0)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	idle := link2.Quick{}
	streaming := func(m link2.Mode) link2.Quick { return link2.Quick{Streaming: true, Mode: m} }

	tr := modeTracker{desired: link2.ModeTracking}
	steps := []struct {
		name string
		q    link2.Quick
		at   time.Duration
		want modeAction
	}{
		{"idle", idle, 0, modeNothing},
		{"stream starts", streaming(link2.ModeNormal), time.Second, modeNothing},
		{"still warming up", streaming(link2.ModeNormal), 2 * time.Second, modeNothing},
		{"warm: write", streaming(link2.ModeNormal), 3 * time.Second, modeWrite},
		{"changing", streaming(link2.ModeChanging), 4 * time.Second, modeNothing},
		{"settled", streaming(link2.ModeTracking), 6 * time.Second, modeNothing},
		{"palm gesture stops tracking", streaming(link2.ModeNormal), 10 * time.Second, modeAdopt},
		{"adopted", streaming(link2.ModeNormal), 11 * time.Second, modeNothing},
		{"stream ends", idle, 12 * time.Second, modeNothing},
	}
	for _, s := range steps {
		if got := tr.observe(s.q, at(s.at)); got != s.want {
			t.Fatalf("%s: got %v, want %v", s.name, got, s.want)
		}
	}
	if tr.desired != link2.ModeNormal {
		t.Fatalf("desired after adopting: %v", tr.desired)
	}

	// Chosen while idle: written once the next stream is warm.
	if tr.set(link2.ModeAutoFraming, at(13*time.Second)) {
		t.Fatal("set while idle asks for a write")
	}
	tr.observe(streaming(link2.ModeNormal), at(20*time.Second))
	if got := tr.observe(streaming(link2.ModeNormal), at(22*time.Second)); got != modeWrite {
		t.Fatalf("next stream: got %v, want write", got)
	}
	// Chosen while streaming: written at once, and not adopted back
	// while the camera is still switching.
	if !tr.set(link2.ModeTracking, at(30*time.Second)) {
		t.Fatal("set while streaming does not write")
	}
	if got := tr.observe(streaming(link2.ModeAutoFraming), at(31*time.Second)); got != modeNothing {
		t.Fatalf("right after set: got %v", got)
	}
	// A stream already in the desired mode needs no write.
	tr2 := modeTracker{desired: link2.ModeNormal}
	tr2.observe(streaming(link2.ModeNormal), at(0))
	if got := tr2.observe(streaming(link2.ModeNormal), at(2*time.Second)); got != modeNothing {
		t.Fatalf("already normal: got %v", got)
	}
}

func TestConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.json")
	c, err := loadConfig(path)
	if err != nil || c.Mode != link2.ModeNormal || len(c.Presets) != 0 {
		t.Fatalf("missing config: %+v, %v", c, err)
	}
	want := config{Mode: link2.ModeTracking, Presets: []Preset{{Name: "Desk", Pan: 3600, Tilt: -7200, Zoom: 150}}}
	if err := want.save(path); err != nil {
		t.Fatal(err)
	}
	got, err := loadConfig(path)
	if err != nil || got.Mode != want.Mode || len(got.Presets) != 1 || got.Presets[0] != want.Presets[0] {
		t.Fatalf("got %+v, %v", got, err)
	}
}
