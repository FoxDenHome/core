package cpugen

import (
	"strings"
	"testing"
)

// The CPUs we own.
func TestOurCPUs(t *testing.T) {
	for _, c := range []struct {
		host, vendor            string
		family, model, stepping int
		want                    string
	}{
		{"bengalfox", "GenuineIntel", 6, 79, 1, "Broadwell-EP"},
		{"islandfox", "AuthenticAMD", 25, 117, 2, "Zen 4"},
		{"icefox", "GenuineIntel", 6, 85, 4, "Skylake"},
		{"fennec", "AuthenticAMD", 26, 68, 0, "Zen 5"},
	} {
		g, ok := X86(c.vendor, c.family, c.model, c.stepping)
		if !ok || !strings.HasPrefix(g.Name, c.want) {
			t.Errorf("%s: got %+v, want %s", c.host, g, c.want)
		}
	}
	if _, ok := X86("AuthenticAMD", 0x1a, 0xff, 0); ok {
		t.Error("unknown model got a name")
	}
}

func TestLevel(t *testing.T) {
	flags := map[string]bool{}
	for i, set := range levels {
		if got := Level(flags); got != i+1 {
			t.Errorf("level %d, want %d", got, i+1)
		}
		for _, f := range set {
			flags[f] = true
		}
	}
	if Level(flags) != 4 {
		t.Error("not v4 with every flag")
	}
}
