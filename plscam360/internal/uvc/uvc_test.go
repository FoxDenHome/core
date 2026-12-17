package uvc

import (
	"testing"
	"unsafe"
)

func TestGUID(t *testing.T) {
	g := MustGUID("FAF1672D-B71B-4793-8C91-7B1C9B7F95F8")
	// Descriptor byte order: the first three groups little-endian.
	want := GUID{0x2D, 0x67, 0xF1, 0xFA, 0x1B, 0xB7, 0x93, 0x47, 0x8C, 0x91, 0x7B, 0x1C, 0x9B, 0x7F, 0x95, 0xF8}
	if g != want {
		t.Fatalf("got % x", g[:])
	}
	if s := g.String(); s != "FAF1672D-B71B-4793-8C91-7B1C9B7F95F8" {
		t.Fatalf("String: %s", s)
	}
	if _, err := ParseGUID("nope"); err == nil {
		t.Fatal("bad GUID parsed")
	}
}

func TestExtensionUnits(t *testing.T) {
	g := MustGUID("E307E649-4618-A3FF-82FC-2D8B5F216773")
	xu := append([]byte{26, 0x24, 0x06, 10}, g[:]...)
	xu = append(xu, 0, 0, 0, 0, 0, 0)
	descs := []byte{9, 0x02, 0, 0, 0, 0, 0, 0, 0}             // configuration
	descs = append(descs, 9, 0x04, 0, 0, 0, 0x0e, 0x01, 0, 0) // VideoControl interface
	descs = append(descs, xu...)
	descs = append(descs, 9, 0x04, 1, 0, 0, 0x0e, 0x02, 0, 0) // VideoStreaming
	other := append([]byte(nil), xu...)
	other[3] = 99 // an "extension unit" outside VideoControl is ignored
	descs = append(descs, other...)
	units := ExtensionUnits(descs)
	if len(units) != 1 || units[g] != 10 {
		t.Fatalf("got %v", units)
	}
	// Truncated input must not panic.
	ExtensionUnits(descs[:len(descs)-3])
}

func TestSnap(t *testing.T) {
	pan := Control{Type: CtrlTypeInteger, Min: -522000, Max: 522000, Step: 3600}
	for _, tc := range []struct{ in, want int32 }{
		{0, 0}, {1000, 0}, {1900, 3600}, {-1900, -3600}, {999999, 522000}, {-999999, -522000},
	} {
		if got := pan.Snap(tc.in); got != tc.want {
			t.Errorf("Snap(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
	b := Control{Type: CtrlTypeBoolean, Min: 0, Max: 1, Step: 1}
	if b.Snap(5) != 1 || b.Snap(0) != 0 {
		t.Fatal("boolean snap")
	}
}

func TestStructSizes(t *testing.T) {
	for name, got := range map[string]uintptr{
		"uvc_xu_control_query": unsafe.Sizeof(uvcXUQuery{}),
		"v4l2_capability":      unsafe.Sizeof(v4l2Capability{}),
		"v4l2_queryctrl":       unsafe.Sizeof(v4l2QueryCtrl{}),
		"v4l2_querymenu":       unsafe.Sizeof(v4l2QueryMenu{}),
		"v4l2_requestbuffers":  unsafe.Sizeof(v4l2RequestBuffers{}),
		"v4l2_buffer":          unsafe.Sizeof(v4l2Buffer{}),
	} {
		want := map[string]uintptr{"uvc_xu_control_query": 16, "v4l2_capability": 104, "v4l2_queryctrl": 68,
			"v4l2_querymenu": 44, "v4l2_requestbuffers": 20, "v4l2_buffer": 88}[name]
		if got != want {
			t.Errorf("%s: %d bytes, want %d", name, got, want)
		}
	}
}
