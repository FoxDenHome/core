package ui

import (
	"regexp"
	"testing"
	"time"
	"unicode/utf8"
)

var ansiRegexp = regexp.MustCompile("\x1b\\[[0-9;]*m")

func TestRenderFitsWidth(t *testing.T) {
	st := &status{
		color:       true,
		start:       time.Now().Add(-time.Hour),
		phase:       "Storing",
		phaseStart:  time.Now().Add(-time.Minute),
		targetKind:  "target",
		target:      "/very/long/target/path/that/goes/on/and/on/and/on",
		targetIdx:   2,
		targetCount: 3,
		file:        "/very/long/target/path/that/goes/on/and/on/and/on/some/deeply/nested/file.mkv",
		fileSize:    20 << 30,
		fileStart:   time.Now().Add(-time.Minute),
		samples: []sample{
			{at: time.Now().Add(-5 * time.Second), bytes: 0},
			{at: time.Now(), bytes: 1 << 30},
		},
		tapeBarcode: "ABC123L8",
		tapeSize:    12 << 40,
		tapeFree:    2 << 40,
		totalFiles:  23456,
		totalBytes:  1 << 40,
		filesDone:   12345,
		bytesDone:   512 << 30,
		unchanged:   1234567,
	}
	st.fileDone.Store(5 << 30)

	for _, width := range []int{1, 20, 40, 80, 200} {
		lines := st.render(width)
		if len(lines) != 6 {
			t.Fatalf("width %d: expected 6 lines, got %d", width, len(lines))
		}
		for _, l := range lines {
			visible := utf8.RuneCountInString(ansiRegexp.ReplaceAllString(l, ""))
			if visible > max(width, minLineWidth) {
				t.Errorf("width %d: line is %d wide: %q", width, visible, l)
			}
		}
	}
}

func TestRenderBar(t *testing.T) {
	for _, tc := range []struct {
		frac   float64
		width  int
		filled string
		empty  string
	}{
		{0, 4, "", "░░░░"},
		{1, 4, "████", ""},
		{0.5, 4, "██", "░░"},
		{0.5625, 4, "██▎", "░"},
		{2, 2, "██", ""},
		{0.5, 0, "", ""},
	} {
		filled, empty := renderBar(tc.frac, tc.width)
		if filled != tc.filled || empty != tc.empty {
			t.Errorf("renderBar(%v, %d) = %q, %q; want %q, %q", tc.frac, tc.width, filled, empty, tc.filled, tc.empty)
		}
	}
}

func TestTruncateMiddle(t *testing.T) {
	for _, tc := range []struct {
		in    string
		limit int
		want  string
	}{
		{"abcdef", 10, "abcdef"},
		{"abcdef", 5, "ab…ef"},
		{"abcdef", 4, "a…ef"},
		{"abcdef", 1, "…"},
		{"abcdef", 0, ""},
	} {
		if got := truncateMiddle(tc.in, tc.limit); got != tc.want {
			t.Errorf("truncateMiddle(%q, %d) = %q; want %q", tc.in, tc.limit, got, tc.want)
		}
	}
}

func TestFormatCount(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567"} {
		if got := formatCount(n); got != want {
			t.Errorf("formatCount(%d) = %q; want %q", n, got, want)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                            "0:00",
		59 * time.Second:             "0:59",
		61 * time.Second:             "1:01",
		time.Hour + 2*time.Second:    "1:00:02",
		26*time.Hour + 3*time.Minute: "26:03:00",
	} {
		if got := formatDuration(d); got != want {
			t.Errorf("formatDuration(%v) = %q; want %q", d, got, want)
		}
	}
}
