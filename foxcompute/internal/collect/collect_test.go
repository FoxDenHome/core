package collect

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const epyc = `processor	: 0
vendor_id	: AuthenticAMD
cpu family	: 25
model		: 1
model name	: AMD EPYC-Milan   Processor
stepping	: 1
physical id	: 0
core id		: 0
flags		: fpu aes avx avx2 hypervisor cx16 lahf_lm popcnt sse4_1 sse4_2 ssse3 bmi1 bmi2 f16c fma abm movbe xsave

processor	: 1
physical id	: 0
core id		: 0
flags		: fpu

processor	: 2
physical id	: 0
core id		: 1
`

func TestParseCPUInfo(t *testing.T) {
	c := parseCPUInfo(epyc)
	if c.Threads != 3 || c.Cores != 2 || c.Sockets != 1 || c.Level != 3 {
		t.Errorf("topology: %+v", c)
	}
	if c.Model != "AMD EPYC-Milan Processor" || c.Generation != "Zen 3 (Milan)" {
		t.Errorf("names: %+v", c)
	}
}

func TestParseCPUInfoARM(t *testing.T) {
	c := parseCPUInfo("processor\t: 0\nFeatures\t: asimd atomics\nCPU implementer\t: 0x41\nCPU part\t: 0xd0c\n\nprocessor\t: 1\n")
	if c.Generation != "Neoverse N1" || c.Cores != 2 {
		t.Errorf("%+v", c)
	}
}

func module(size, kind byte, speed uint16) []byte {
	s := make([]byte, 0x28)
	s[0], s[1], s[0x0c], s[0x12] = 17, byte(len(s)), size, kind
	s[0x20], s[0x21] = byte(speed), byte(speed>>8)
	return append(s, 'A', 0, 0)
}

func TestParseDMI(t *testing.T) {
	var table []byte
	table = append(table, 1, 4, 0, 0, 0, 0) // another type, without strings
	table = append(table, module(1, 0x22, 5600)...)
	table = append(table, module(0, 0x02, 0)...) // empty slot
	table = append(table, module(1, 0x22, 4800)...)
	kind, speed, n := parseDMI(table)
	if kind != "DDR5" || speed != 4800 || n != 2 {
		t.Errorf("%s %d %d", kind, speed, n)
	}
	for i := range table { // cut off anywhere, it must not panic
		parseDMI(table[:i])
	}
}

func TestParseNvidia(t *testing.T) {
	g := parseNvidia("Tesla P4, 7680, 1024, 12\nbroken\n")
	if len(g) != 1 || g[0].VRAMGB != 7.5 || *g[0].BusyPercent != 12 {
		t.Errorf("%+v", g)
	}
}

func TestClaimMemory(t *testing.T) {
	dir := t.TempDir()
	for name, stat := range map[string]string{
		"foxcompute-claim-3.service": "anon 2147483648\nfile 9663676416\nkernel 5\nshmem 1073741824\nanon_thp 7",
		"foxcompute-claim-x.service": "anon 2147483648",
	} {
		if err := errors.Join(os.Mkdir(filepath.Join(dir, name), 0o700), os.WriteFile(filepath.Join(dir, name, "memory.stat"), []byte(stat), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if got := claimMemory(dir); len(got) != 1 || got[3] != 3 {
		t.Errorf("%v", got)
	}
}

func TestEmulated(t *testing.T) {
	const arm64 = "enabled\ninterpreter /run/binfmt/aarch64-linux\nflags: PF\noffset 0\nmagic 7f454c460201010000000000000000000200b700\nmask ffffffffffffff00ffffffffffff00fffeffffff"
	dir := t.TempDir()
	for name, entry := range map[string]string{
		"status":        "enabled",
		"aarch64-linux": arm64,
		"qemu-aarch64":  arm64,
		"qemu-x86_64":   strings.Replace(arm64, "0200b700", "02003e00", 1),
		"qemu-riscv64":  strings.Replace(strings.Replace(arm64, "0200b700", "0200f300", 1), "enabled", "disabled", 1),
		"qemu-ppc64le":  strings.Replace(strings.Replace(arm64, "0200b700", "02001500", 1), "PF", "P", 1),
		"qemu-s390x":    "enabled\ninterpreter /usr/bin/qemu-s390x\nflags: OCF\noffset 0\nmagic 7f454c4602020100000000000000000000020016",
		"appimage":      "enabled\ninterpreter /x\nflags: F\noffset 0\nmagic 7f454c462e2e2e2e414902",
		"DOSWin":        "enabled\ninterpreter /usr/bin/wine\nflags: F\noffset 0\nmagic 4d5a",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(entry+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(emulated(dir, "x86_64"), " "); got != "aarch64 s390x" {
		t.Errorf("%q", got)
	}
	if got := emulated(filepath.Join(dir, "none"), "x86_64"); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

func TestBattery(t *testing.T) {
	type supply map[string]string
	mains := func(online string) supply { return supply{"type": "Mains", "online": online} }
	bat := func(status, capacity string) supply {
		return supply{"type": "Battery", "status": status, "present": "1", "capacity": capacity}
	}
	const unknown = -1
	for name, c := range map[string]struct {
		supplies map[string]supply
		on       bool
		percent  int
	}{
		"none":                    {nil, false, unknown},
		"desktop with a mouse":    {map[string]supply{"hidpp_battery_0": {"type": "Battery", "scope": "Device", "status": "Discharging", "capacity": "5"}}, false, unknown},
		"unplugged":               {map[string]supply{"ACAD": mains("0"), "BAT1": bat("Discharging", "80")}, true, 80},
		"unplugged, no mains":     {map[string]supply{"BAT1": bat("Discharging", "80")}, true, 80},
		"charging":                {map[string]supply{"ACAD": mains("1"), "BAT1": bat("Charging", "0")}, false, 0},
		"full":                    {map[string]supply{"ACAD": mains("1"), "BAT1": bat("Not charging", "100")}, false, 100},
		"plugged in, discharging": {map[string]supply{"ACAD": mains("1"), "BAT1": bat("Discharging", "100")}, false, 100},
		"mains listed last":       {map[string]supply{"BAT1": bat("Discharging", "100"), "ZAC": mains("1")}, false, 100},
		"two":                     {map[string]supply{"ACAD": mains("1"), "BAT0": bat("Charging", "5"), "BAT1": bat("Charging", "90")}, false, 5},
		"not present":             {map[string]supply{"ACAD": mains("1"), "BAT1": {"type": "Battery", "present": "0", "capacity": "0"}}, false, unknown},
		"charge unknown":          {map[string]supply{"BAT1": {"type": "Battery", "status": "Discharging"}}, true, unknown},
	} {
		dir := t.TempDir()
		for s, files := range c.supplies {
			if err := os.Mkdir(filepath.Join(dir, s), 0o700); err != nil {
				t.Fatal(err)
			}
			for f, v := range files {
				if err := os.WriteFile(filepath.Join(dir, s, f), []byte(v+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		on, p := battery(dir)
		percent := unknown
		if p != nil {
			percent = *p
		}
		if on != c.on || percent != c.percent {
			t.Errorf("%s: %v, %d%%", name, on, percent)
		}
	}
}

// This machine, whatever it is.
func TestCollect(t *testing.T) {
	c := New(Options{Disks: []string{"/", "/tmp"}})
	c.Collect(context.Background())
	r := c.Collect(context.Background())
	if r.CPU.Threads == 0 || r.Memory.TotalGB == 0 || strings.TrimSpace(r.System.Kernel) == "" {
		t.Errorf("%+v", r)
	}
	if r.Load.CPUPercent < 0 || r.Load.CPUPercent > 100 {
		t.Errorf("CPU at %v%%", r.Load.CPUPercent)
	}
}

func TestClaimCores(t *testing.T) {
	dir := t.TempDir()
	set := func(unit string, usec int) {
		t.Helper()
		d := filepath.Join(dir, "foxcompute.slice", unit)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "cpu.stat"), fmt.Appendf(nil, "usage_usec %d\nuser_usec 1\n", usec), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := New(Options{})
	start := time.Now()
	step := func(after time.Duration) map[int]float64 {
		_, cores := c.top(start.Add(after), dir)
		c.lastTime = start.Add(after)
		return cores
	}
	set("foxcompute-claim-1.service", 1_000_000)
	set("foxcompute-net-1.service", 1_000_000)
	if got := step(0); len(got) != 0 {
		t.Errorf("a rate from one number: %v", got)
	}
	set("foxcompute-claim-1.service", 26_000_000)
	set("foxcompute-net-1.service", 26_000_000)
	set("foxcompute-claim-12.service", 5)
	if got := step(10 * time.Second); len(got) != 1 || got[1] != 2.5 {
		t.Errorf("%v", got)
	}
	set("foxcompute-claim-1.service", 7) // another claim got the login
	if got := step(20 * time.Second); len(got) != 1 || got[12] != 0 {
		t.Errorf("%v", got)
	}
}
