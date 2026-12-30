package collect

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/cpugen"
	"github.com/FoxDenHome/core/foxcompute/internal/mactop"
	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

// macOS has no /proc, and its own interfaces need cgo, which rules out building for it on
// Linux. So this reads what its tools print. It isn't in a _darwin.go, to be tested anywhere.

// output is what a program prints, also if it fails: sysctl does if it doesn't know one of the names.
func output(ctx context.Context, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C") // no decimal commas
	b, _ := cmd.Output()
	return string(b)
}

var sysctls = []string{
	"hw.memsize", "hw.physicalcpu", "hw.logicalcpu", "hw.packages", "hw.model", "machdep.cpu.brand_string",
	"kern.osproductversion", "kern.osrelease", "kern.boottime", "kern.hv_vmm_present", "vm.loadavg", "vm.swapusage",
}

var (
	macCharge    = regexp.MustCompile(`InternalBattery.*\t(\d+)%`)
	macNoVoltage = regexp.MustCompile(`"Voltage" = 0\s`)
)

// macBattery is battery for what pmset and ioreg (of AppleSmartBattery) print. A MacBook whose
// battery was taken out still says that it has one, at 1%, but without any voltage.
func macBattery(out, details string) (on bool, percent *int) {
	if macNoVoltage.MatchString(details) {
		return false, nil
	}
	if m := macCharge.FindStringSubmatch(out); m != nil {
		if charge, err := strconv.Atoi(m[1]); err == nil {
			percent = &charge
		}
	}
	return strings.Contains(out, "'Battery Power'"), percent
}

func (c *Collector) collectMac(ctx context.Context, now time.Time) report.Report {
	sys := pairs(c.run(ctx, "/usr/sbin/sysctl", sysctls...))
	num := func(k string) int {
		n, _ := strconv.Atoi(sys[k])
		return n
	}
	r := report.Report{Time: now.UTC(), Disks: disks(c.opt.Disks)}
	for i := range r.Disks {
		r.Disks[i].FS = "apfs"
	}
	r.CPU = report.CPU{
		Model: sys["machdep.cpu.brand_string"], Arch: arch(),
		Sockets: max(1, num("hw.packages")), Cores: num("hw.physicalcpu"), Threads: num("hw.logicalcpu"),
	}
	if gen, ok := cpugen.Apple(r.CPU.Model); ok {
		r.CPU.Vendor, r.CPU.Generation, r.CPU.Year = "Apple", gen.Name, gen.Year
	}

	total, _ := strconv.ParseUint(sys["hw.memsize"], 10, 64)
	r.Memory.TotalGB = gb(total)
	r.Memory.AvailableGB = gb(total - min(total, macMemoryUsed(c.run(ctx, "/usr/bin/vm_stat"))))
	r.Memory.SwapTotalGB, r.Memory.SwapFreeGB = macSwap(sys["vm.swapusage"])

	r.System = report.System{
		Platform: report.MacOS, OS: strings.TrimSpace("macOS " + sys["kern.osproductversion"]), Kernel: sys["kern.osrelease"],
		Machine: strings.TrimSpace("Apple " + sys["hw.model"]), VM: sys["kern.hv_vmm_present"] == "1", Tools: macTools(),
	}
	r.System.OnBattery, r.System.BatteryPercent = macBattery(
		c.run(ctx, "/usr/bin/pmset", "-g", "batt"),
		c.run(ctx, "/usr/sbin/ioreg", "-r", "-d", "1", "-w", "0", "-n", "AppleSmartBattery"),
	)
	if m := macBoot.FindStringSubmatch(sys["kern.boottime"]); m != nil {
		boot, _ := strconv.ParseInt(m[1], 10, 64)
		r.System.UptimeS = max(0, now.Unix()-boot)
	}

	if f := strings.Fields(strings.Trim(sys["vm.loadavg"], "{} ")); len(f) == 3 {
		r.Load.Load1, _ = strconv.ParseFloat(f[0], 64)
		r.Load.Load5, _ = strconv.ParseFloat(f[1], 64)
		r.Load.Load15, _ = strconv.ParseFloat(f[2], 64)
	}
	// The first of the two is from since it started, the second from the 2 seconds between them
	top := c.run(ctx, "/usr/bin/top", "-l", "2", "-s", "2", "-stats", mactop.Stats)
	r.Load.CPUPercent = macCPU(top)
	r.ClaimCores, r.ClaimMemoryGB = macClaims(mactop.Parse(top), c.opt.ClaimUIDs)
	r.Top = macTop(c.run(ctx, "/bin/ps", "-Aceo", "pcpu=,rss=,comm="))

	// It has the machine's memory, and none of its own
	if m := macGPU.FindStringSubmatch(c.run(ctx, "/usr/sbin/ioreg", "-r", "-d", "1", "-w", "0", "-c", "IOAccelerator")); m != nil && r.CPU.Vendor == "Apple" {
		busy, _ := strconv.Atoi(m[1])
		r.GPUs = []report.GPU{{Name: r.CPU.Model + " GPU", BusyPercent: &busy}}
	}
	return r
}

var (
	macBoot = regexp.MustCompile(`\bsec = (\d+)`)
	macGPU  = regexp.MustCompile(`"Device Utilization %"=(\d+)`)
	macIdle = regexp.MustCompile(`CPU usage:.* ([0-9.]+)% idle`)
	macPage = regexp.MustCompile(`page size of (\d+) bytes`)
	macSize = regexp.MustCompile(`(total|free) = ([0-9.]+)M`)
)

func pairs(text string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(text) {
		if k, v, ok := strings.Cut(line, ":"); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// macMemoryUsed is what Activity Monitor calls used: what is neither free nor a cache.
func macMemoryUsed(vmStat string) uint64 {
	page := uint64(16384)
	if m := macPage.FindStringSubmatch(vmStat); m != nil {
		page, _ = strconv.ParseUint(m[1], 10, 64)
	}
	all := pairs(vmStat)
	pages := func(k string) uint64 {
		n, _ := strconv.ParseUint(strings.TrimSuffix(all[k], "."), 10, 64)
		return n
	}
	anonymous, purgeable := pages("Anonymous pages"), pages("Pages purgeable")
	return page * (anonymous - min(anonymous, purgeable) + pages("Pages wired down") + pages("Pages occupied by compressor"))
}

func macSwap(usage string) (total, free float64) {
	for _, m := range macSize.FindAllStringSubmatch(usage, -1) {
		mb, _ := strconv.ParseFloat(m[2], 64)
		if m[1] == "total" {
			total = round(mb / 1024)
		} else {
			free = round(mb / 1024)
		}
	}
	return total, free
}

func macCPU(top string) float64 {
	all := macIdle.FindAllStringSubmatch(top, -1)
	if len(all) == 0 {
		return 0
	}
	idle, _ := strconv.ParseFloat(all[len(all)-1][1], 64)
	return round(min(100, max(0, 100-idle)))
}

// macClaims is what the claims use, by the number of their login: all that its user runs.
func macClaims(all []mactop.Process, uids int) (cores, memoryGB map[int]float64) {
	if uids == 0 {
		return nil, nil
	}
	percent, bytes := map[int]float64{}, map[int]uint64{}
	for _, p := range all {
		if slot := p.UID - uids; slot >= 1 && slot <= 99 {
			percent[slot] += p.Percent
			bytes[slot] += p.Bytes
		}
	}
	cores, memoryGB = map[int]float64{}, map[int]float64{}
	for slot := range bytes {
		cores[slot], memoryGB[slot] = round(percent[slot]/100), gb(bytes[slot])
	}
	return cores, memoryGB
}

// macTop adds up the processes of the same name, as there are no units.
func macTop(ps string) []report.Unit {
	type use struct{ percent, kb float64 }
	all := map[string]use{}
	for line := range strings.Lines(ps) {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		percent, _ := strconv.ParseFloat(f[0], 64)
		kb, _ := strconv.ParseFloat(f[1], 64)
		name := strings.Join(f[2:], " ")
		all[name] = use{all[name].percent + percent, all[name].kb + kb}
	}
	var out []report.Unit
	for name, u := range all {
		out = append(out, report.Unit{Name: name, Cores: round(u.percent / 100), MemoryGB: round(u.kb / (1 << 20))})
	}
	return busiest(out)
}

// macTools are not looked up in /usr/bin, where macOS has a clang that only offers to install one.
func macTools() []string {
	out := []string{}
	for path, tool := range map[string]string{
		"/nix/var/nix/daemon-socket":                        "nix",
		"/Applications/Xcode.app":                           "xcode",
		"/Library/Developer/CommandLineTools/usr/bin/clang": "clang",
		"/opt/homebrew/bin/brew":                            "brew",
		"/opt/homebrew/bin/go":                              "go",
		"/usr/local/go/bin/go":                              "go",
		"/opt/homebrew/bin/cargo":                           "cargo",
		"/opt/homebrew/bin/cmake":                           "cmake",
	} {
		if _, err := os.Stat(path); err == nil {
			out = append(out, tool)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
