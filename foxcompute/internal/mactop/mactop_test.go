package mactop

import (
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	got := Parse(`Processes: 2 total, 2 running, 5 threads
CPU usage: 14.5% user, 18.46% sys, 67.48% idle

PID    UID %CPU MEM
1      0   0.0  9G

Processes: 3 total, 2 running, 5 threads
PhysMem: 60G used (5387M wired, 12G compressor), 3573M unused.

PID    UID   %CPU  MEM
99998  60801 150.5 27M+
400    0     0.0   1329K
7      -2    0.1   2G-
`)
	if want := []Process{{99998, 60801, 150.5, 27 << 20}, {400, 0, 0, 1329 << 10}, {7, -2, 0.1, 2 << 30}}; !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
	if got := Parse(""); got != nil {
		t.Errorf("%+v", got)
	}
}
