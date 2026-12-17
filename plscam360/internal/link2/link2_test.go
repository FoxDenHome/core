package link2

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

// viewStateIdle is unit 9 selector 2 as read from a Link 2 Pro (firmware
// v0.2.9.8), idle and parked: mode 0, status 0x10, 36 zero bytes, then pan
// 30.7°, tilt -84.9°, roll 0, zoom 1.00×, flags 0x0823 (privacy on).
var viewStateIdle = "0010" + strings.Repeat("00", 36) +
	"33010000" + "affcffff" + "00000000" + "64000000" + "2308" + "0000000001"

func TestParseViewState(t *testing.T) {
	b, _ := hex.DecodeString(viewStateIdle)
	if len(b) != 61 {
		t.Fatalf("fixture is %d bytes", len(b))
	}
	v := parseViewState(b)
	if v.mode != ModeNormal || v.status != 0x10 || v.pan != 307 || v.tilt != -849 || v.zoom != 100 || !v.privacy {
		t.Fatalf("got %+v", v)
	}
	b[0] = 2 // tracking as older tools write it reads as auto composition
	if v := parseViewState(b); v.mode != ModeTracking {
		t.Fatalf("mode 2 read as %v", v.mode)
	}
	if v := parseViewState([]byte{0xff}); v.mode != ModeNormal {
		t.Fatal("short payload")
	}
}

func TestModeRequest(t *testing.T) {
	cur, _ := hex.DecodeString(viewStateIdle)
	req := modeRequest(cur, ModeTracking)
	if req[0] != byte(ModeTracking) || req[1] != 0 {
		t.Fatalf("head % x", req[:2])
	}
	if !bytes.Equal(req[2:], cur[2:]) {
		t.Fatal("request changed more than mode and status")
	}
	if cur[0] != 0 {
		t.Fatal("modeRequest modified its input")
	}
}

func TestModeNames(t *testing.T) {
	for _, m := range Modes {
		if m.String() == "" || m == ModeOverhead || m == ModeDeskView {
			t.Fatalf("mode %d offered: %q", m, m)
		}
	}
}
