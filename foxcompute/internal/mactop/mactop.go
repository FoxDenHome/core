// Package mactop reads what macOS's top says about processes. It is setuid root, so it
// works for any user, and its memory is the footprint: what ps has counts what processes share
// for each of them, and leaves out what is compressed.
package mactop

import (
	"strconv"
	"strings"
)

// Stats is what Parse needs to be given to -stats.
const Stats = "pid,uid,cpu,mem"

type Process struct {
	PID, UID int
	Percent  float64 // of a thread, since the sample before; 0 in the first one
	Bytes    uint64
}

// Parse returns the processes of the last sample in top's output.
func Parse(out string) []Process {
	var all []Process
	in := false
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		switch {
		case len(f) > 1 && f[0] == "PID" && f[1] == "UID":
			all, in = nil, true
			continue
		case strings.HasPrefix(line, "Processes:"): // the next sample
			in = false
		}
		if !in || len(f) < 4 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		uid, err2 := strconv.Atoi(f[1])
		if err != nil || err2 != nil {
			continue
		}
		percent, _ := strconv.ParseFloat(f[2], 64)
		all = append(all, Process{pid, uid, percent, size(f[3])})
	}
	return all
}

// size reads the likes of 1329K, and 27M+ for what has grown.
func size(s string) uint64 {
	s = strings.TrimRight(s, "+-")
	shift := map[string]int{"B": 0, "K": 10, "M": 20, "G": 30, "T": 40}
	for unit, by := range shift {
		if n, ok := strings.CutSuffix(s, unit); ok {
			v, _ := strconv.ParseUint(n, 10, 64)
			return v << by
		}
	}
	v, _ := strconv.ParseUint(s, 10, 64)
	return v
}
