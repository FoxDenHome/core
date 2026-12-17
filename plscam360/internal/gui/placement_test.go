package gui

import "testing"

func TestPopupPlacement(t *testing.T) {
	screen := rect{x: 1920, y: 0, w: 2560, h: 1440}
	const w, h = 400, 500
	for _, tc := range []struct {
		name   string
		cx, cy int
		want   placement
	}{
		{"bottom panel, tray at right", 1920 + 2400, 1420,
			placement{anchors: anchorBottom | anchorLeft, left: 2560 - 400, x: 1920 + 2160, y: 940}},
		{"bottom panel, centred", 1920 + 1280, 1430,
			placement{anchors: anchorBottom | anchorLeft, left: 1080, x: 1920 + 1080, y: 940}},
		{"top panel, tray at left", 1920 + 10, 5,
			placement{anchors: anchorTop | anchorLeft, left: 0, x: 1920, y: 0}},
		{"left panel", 1920 + 20, 700,
			placement{anchors: anchorLeft | anchorTop, top: 450, x: 1920, y: 450}},
		{"right panel near bottom", 1920 + 2550, 1300,
			placement{anchors: anchorRight | anchorTop, top: 940, x: 1920 + 2160, y: 940}},
		{"click off screen is clamped", 0, 99999,
			placement{anchors: anchorBottom | anchorLeft, left: 0, x: 1920, y: 940}},
	} {
		if got := popupPlacement(tc.cx, tc.cy, screen, w, h); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
