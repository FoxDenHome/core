// Package collect measures the machine it runs on, from /proc and /sys, or on a Mac from what
// its tools print (mac.go).
package collect

import (
	"bufio"
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/cpugen"
	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

type Options struct {
	Hostname  string   // what to report as, if not the host name
	Disks     []string // paths whose filesystems to report
	DMI       string   // copy of /sys/firmware/dmi/tables/DMI, which only root can read
	PCIIDs    string   // pci.ids, for the names of GPUs
	NvidiaSMI string   // nvidia-smi, for NVIDIA's VRAM and load
	ClaimUIDs int      // on a Mac, login N of the claims has this UID plus N; 0 if there are none
}

// Collector keeps the counters of the last call, as rates need two.
type Collector struct {
	opt       Options
	pciNames  map[string]string
	lastTime  time.Time
	busy, all uint64
	units     map[string]uint64
	run       func(ctx context.Context, name string, args ...string) string // for tests
}

func New(opt Options) *Collector {
	return &Collector{opt: opt, pciNames: map[string]string{}, run: output}
}

func (c *Collector) Collect(ctx context.Context) report.Report {
	host := c.opt.Hostname
	if host == "" {
		host, _ = os.Hostname()
	}
	r := c.collect(ctx, time.Now())
	r.Hostname = host
	return r
}

func (c *Collector) collect(ctx context.Context, now time.Time) report.Report {
	if runtime.GOOS == "darwin" {
		return c.collectMac(ctx, now)
	}
	r := report.Report{
		Time:   now.UTC(),
		CPU:    cpu(),
		Memory: memory(c.opt.DMI),
		GPUs:   c.gpus(ctx),
		Disks:  disks(c.opt.Disks),
		System: system(),
	}
	r.System.VM = slices.Contains(r.CPU.Features, "hypervisor")
	r.Load = c.load()
	r.Top, r.ClaimCores = c.top(now, "/sys/fs/cgroup")
	r.ClaimMemoryGB = claimMemory("/sys/fs/cgroup/foxcompute.slice")
	c.lastTime = now
	return r
}

func readString(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readUint(path string) uint64 {
	n, _ := strconv.ParseUint(readString(path), 10, 64)
	return n
}

func round(v float64) float64 { return math.Round(v*10) / 10 }

func gb[T uint64 | int64](bytes T) float64 { return round(float64(bytes) / (1 << 30)) }

// The flags worth choosing a machine by, out of the hundred or so there are.
var wantedFlags = []string{
	"aes", "vaes", "sha_ni", "avx", "avx2", "avx_vnni", "avx512f", "avx512bw", "avx512vl", "avx512_vnni",
	"avx512_bf16", "avx512_fp16", "amx_tile", "amx_int8", "amx_bf16", "bmi2", "fma", "gfni", "rdrand",
	"vmx", "svm", "hypervisor", "asimd", "sve", "sve2", "sha2", "atomics", "i8mm", "bf16",
}

func cpu() report.CPU {
	f, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return report.CPU{Arch: arch(), Threads: runtime.NumCPU()}
	}
	out := parseCPUInfo(string(f))
	out.Arch = arch()
	if out.Arch != "x86_64" {
		out.Level = 0
	}
	if out.Model == "" {
		out.Model = readString("/sys/class/dmi/id/processor_version")
	}
	out.MaxMHz = int(readUint("/sys/devices/system/cpu/cpu0/cpufreq/cpuinfo_max_freq") / 1000)
	out.L3MB = l3()
	out.Emulated = emulated("/proc/sys/fs/binfmt_misc", out.Arch)
	return out
}

// elfKind is what tells architectures apart in the header of a program.
type elfKind struct {
	class   elf.Class
	data    elf.Data
	machine elf.Machine
}

var elfArchs = map[elfKind]string{
	{elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_X86_64}:    "x86_64",
	{elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_AARCH64}:   "aarch64",
	{elf.ELFCLASS32, elf.ELFDATA2LSB, elf.EM_ARM}:       "arm",
	{elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_RISCV}:     "riscv64",
	{elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_PPC64}:     "ppc64le",
	{elf.ELFCLASS64, elf.ELFDATA2MSB, elf.EM_S390}:      "s390x",
	{elf.ELFCLASS64, elf.ELFDATA2LSB, elf.EM_LOONGARCH}: "loongarch64",
}

// emulated is the architectures the kernel has an emulator for. Only those it keeps
// open (flag F), as others aren't found in containers.
func emulated(dir, native string) []string {
	var out []string
	files, _ := filepath.Glob(dir + "/*")
	for _, file := range files {
		if name := filepath.Base(file); name == "register" || name == "status" {
			continue
		}
		if arch := emulates(readString(file)); arch != "" && arch != native {
			out = append(out, arch)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// emulates is the architecture of the programs an entry of binfmt_misc is for, "" if it
// is off, for something else, or doesn't work in containers.
func emulates(entry string) string {
	enabled, fixed, offset := false, false, ""
	var magic []byte
	for line := range strings.Lines(entry) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch k {
		case "enabled":
			enabled = true
		case "flags:":
			fixed = strings.Contains(v, "F")
		case "offset":
			offset = v
		case "magic":
			magic, _ = hex.DecodeString(v)
		}
	}
	if !enabled || !fixed || offset != "0" || len(magic) < 20 || !bytes.HasPrefix(magic, []byte(elf.ELFMAG)) {
		return ""
	}
	kind := elfKind{class: elf.Class(magic[elf.EI_CLASS]), data: elf.Data(magic[elf.EI_DATA])}
	if kind.data == elf.ELFDATA2MSB {
		kind.machine = elf.Machine(binary.BigEndian.Uint16(magic[18:]))
	} else {
		kind.machine = elf.Machine(binary.LittleEndian.Uint16(magic[18:]))
	}
	return elfArchs[kind]
}

func arch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	}
	return runtime.GOARCH
}

func parseCPUInfo(text string) report.CPU {
	var out report.CPU
	first := map[string]string{}
	sockets := map[string]bool{}
	cores := map[string]bool{}
	socket := "0"
	for line := range strings.Lines(text) {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if _, seen := first[k]; !seen {
			first[k] = v
		}
		switch k {
		case "processor":
			out.Threads++
		case "physical id":
			socket = v
			sockets[v] = true
		case "core id":
			cores[socket+"/"+v] = true
		}
	}
	out.Sockets = max(1, len(sockets))
	out.Cores = len(cores)
	if out.Cores == 0 {
		out.Cores = out.Threads
	}
	out.Model = strings.Join(strings.Fields(first["model name"]), " ")
	out.Vendor = first["vendor_id"]
	num := func(k string) int {
		n, _ := strconv.ParseInt(first[k], 0, 64)
		return int(n)
	}
	gen, ok := cpugen.X86(out.Vendor, num("cpu family"), num("model"), num("stepping"))
	if !ok {
		gen, ok = cpugen.ARM(num("CPU implementer"), num("CPU part"))
	}
	if ok {
		out.Generation, out.Year = gen.Name, gen.Year
	}
	flags := map[string]bool{}
	for _, f := range strings.Fields(first["flags"] + " " + first["Features"]) {
		flags[f] = true
	}
	for _, f := range wantedFlags {
		if flags[f] {
			out.Features = append(out.Features, f)
		}
	}
	out.Level = cpugen.Level(flags)
	return out
}

// l3 adds up the distinct level 3 caches.
func l3() float64 {
	seen := map[string]bool{}
	var kb uint64
	dirs, _ := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*/cache/index3")
	for _, d := range dirs {
		cpus := readString(d + "/shared_cpu_list")
		if seen[cpus] {
			continue
		}
		seen[cpus] = true
		n, _ := strconv.ParseUint(strings.TrimSuffix(readString(d+"/size"), "K"), 10, 64)
		kb += n
	}
	return round(float64(kb) / 1024)
}

func memory(dmi string) report.Memory {
	kb := map[string]uint64{}
	for line := range strings.Lines(readString("/proc/meminfo")) {
		f := strings.Fields(line)
		if len(f) >= 2 {
			kb[strings.TrimSuffix(f[0], ":")], _ = strconv.ParseUint(f[1], 10, 64)
		}
	}
	m := report.Memory{
		TotalGB:     gb(kb["MemTotal"] * 1024),
		AvailableGB: gb(kb["MemAvailable"] * 1024),
		SwapTotalGB: gb(kb["SwapTotal"] * 1024),
		SwapFreeGB:  gb(kb["SwapFree"] * 1024),
	}
	if table, err := os.ReadFile(dmi); err == nil {
		m.Type, m.SpeedMTs, m.Modules = parseDMI(table)
	}
	return m
}

var memoryTypes = map[byte]string{
	0x18: "DDR3", 0x1a: "DDR4", 0x1b: "LPDDR", 0x1c: "LPDDR2", 0x1d: "LPDDR3", 0x1e: "LPDDR4",
	0x20: "HBM", 0x21: "HBM2", 0x22: "DDR5", 0x23: "LPDDR5",
}

// parseDMI reads the memory modules (type 17) out of an SMBIOS table.
func parseDMI(t []byte) (kind string, speed, modules int) {
	for len(t) >= 4 {
		size := int(t[1])
		if size < 4 || size > len(t) {
			return
		}
		s := t[:size]
		word := func(off int) int {
			if off+2 > len(s) {
				return 0
			}
			return int(s[off]) | int(s[off+1])<<8
		}
		if s[0] == 17 && word(0x0c) != 0 { // 0: empty slot
			modules++
			if len(s) > 0x12 && kind == "" {
				kind = memoryTypes[s[0x12]]
			}
			v := word(0x20) // the configured speed
			if v == 0 {
				v = word(0x15)
			}
			if speed == 0 || (v > 0 && v < speed) {
				speed = v
			}
		}
		// Strings follow, ended by two zero bytes
		end := bytes.Index(t[size:], []byte{0, 0})
		if end < 0 {
			return
		}
		t = t[size+end+2:]
	}
	return
}

func disks(paths []string) []report.Disk {
	mounts := map[string]string{} // mount point: filesystem type
	for line := range strings.Lines(readString("/proc/self/mounts")) {
		if f := strings.Fields(line); len(f) >= 3 {
			mounts[f[1]] = f[2]
		}
	}
	fsOf := func(p string) string {
		for {
			if fs, ok := mounts[p]; ok || p == "/" {
				return fs
			}
			p = filepath.Dir(p)
		}
	}
	var out []report.Disk
	seen := map[syscall.Fsid]bool{}
	for _, p := range paths {
		var st syscall.Statfs_t
		if syscall.Statfs(p, &st) != nil || st.Blocks == 0 || seen[st.Fsid] {
			continue
		}
		seen[st.Fsid] = true
		out = append(out, report.Disk{
			Path:    p,
			FS:      fsOf(p),
			TotalGB: gb(st.Blocks * uint64(st.Bsize)),
			FreeGB:  gb(st.Bavail * uint64(st.Bsize)),
		})
	}
	return out
}

func system() report.System {
	s := report.System{
		Platform: report.Linux,
		OS:       osName(readString("/etc/os-release")),
		Kernel:   readString("/proc/sys/kernel/osrelease"),
		Machine:  strings.TrimSpace(readString("/sys/class/dmi/id/sys_vendor") + " " + readString("/sys/class/dmi/id/product_name")),
	}
	for _, m := range []string{"kvm_intel", "kvm_amd"} {
		if _, err := os.Stat("/sys/module/" + m); err == nil {
			s.KVM = true
		}
	}
	for tool, path := range map[string]string{
		// Not the socket in it: with Debian's Nix, only a group that we aren't in sees that
		"nix":    "/nix/var/nix/daemon-socket",
		"docker": "/run/docker.sock",
	} {
		if _, err := os.Stat(path); err == nil {
			s.Tools = append(s.Tools, tool)
		}
	}
	for _, bin := range []string{"/usr/bin", "/run/current-system/sw/bin"} {
		for _, tool := range []string{"podman", "gcc", "clang", "cargo", "go", "cmake"} {
			if _, err := os.Stat(bin + "/" + tool); err == nil {
				s.Tools = append(s.Tools, tool)
			}
		}
	}
	slices.Sort(s.Tools)
	s.Tools = slices.Compact(s.Tools)
	s.OnBattery, s.BatteryPercent = battery("/sys/class/power_supply")
	up, _, _ := strings.Cut(readString("/proc/uptime"), ".")
	s.UptimeS, _ = strconv.ParseInt(up, 10, 64)
	return s
}

// OnBattery says whether this machine (not a Mac) runs on a battery.
func OnBattery() bool {
	on, _ := battery("/sys/class/power_supply")
	return on
}

// battery says whether a battery is what the machine runs on, and the charge of its emptiest one
// in percent, nil if there is none that knows. That it discharges isn't enough for the first:
// Framework laptops report that at times when they are full and plugged in, with the charger
// still online.
func battery(dir string) (on bool, percent *int) {
	discharging, plugged := false, false
	supplies, _ := filepath.Glob(dir + "/*")
	for _, p := range supplies {
		if readString(p+"/scope") == "Device" { // of mice and the like
			continue
		}
		switch readString(p + "/type") {
		case "Mains":
			plugged = plugged || readString(p+"/online") == "1"
		case "Battery":
			if readString(p+"/present") == "0" {
				continue
			}
			if charge, err := strconv.Atoi(readString(p + "/capacity")); err == nil && (percent == nil || charge < *percent) {
				percent = &charge
			}
			discharging = discharging || readString(p+"/status") == "Discharging"
		}
	}
	return discharging && !plugged, percent
}

func osName(release string) string {
	for line := range strings.Lines(release) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return "Linux"
}

func (c *Collector) load() report.Load {
	var l report.Load
	if f := strings.Fields(readString("/proc/loadavg")); len(f) >= 3 {
		l.Load1, _ = strconv.ParseFloat(f[0], 64)
		l.Load5, _ = strconv.ParseFloat(f[1], 64)
		l.Load15, _ = strconv.ParseFloat(f[2], 64)
	}
	line, _, _ := strings.Cut(readString("/proc/stat"), "\n")
	var all, idle uint64
	for i, v := range strings.Fields(line) {
		if i == 0 || i > 8 { // guest time is already in user
			continue
		}
		n, _ := strconv.ParseUint(v, 10, 64)
		all += n
		if i == 4 || i == 5 { // idle, iowait
			idle += n
		}
	}
	busy := all - idle
	if all > c.all && busy >= c.busy {
		l.CPUPercent = round(100 * float64(busy-c.busy) / float64(all-c.all))
	}
	c.busy, c.all = busy, all
	l.CPUPressure = pressure("cpu")
	l.MemoryPressure = pressure("memory")
	l.IOPressure = pressure("io")
	return l
}

func pressure(what string) float64 {
	line, _, _ := strings.Cut(readString("/proc/pressure/"+what), "\n")
	for _, f := range strings.Fields(line) {
		if v, ok := strings.CutPrefix(f, "avg60="); ok {
			n, _ := strconv.ParseFloat(v, 64)
			return n
		}
	}
	return 0
}

// claimSlot is the number of the login a unit is for, 0 if it is for none.
func claimSlot(unit string) int {
	number, ok := strings.CutPrefix(strings.TrimSuffix(unit, ".service"), "foxcompute-claim-")
	if !ok {
		return 0
	}
	slot, _ := strconv.Atoi(number)
	return slot
}

// claimMemory is what each claim uses, without the page cache, as that isn't
// missing from the available memory either.
func claimMemory(slice string) map[int]float64 {
	out := map[int]float64{}
	files, _ := filepath.Glob(slice + "/foxcompute-claim-*.service/memory.stat")
	for _, file := range files {
		slot := claimSlot(filepath.Base(filepath.Dir(file)))
		if slot == 0 {
			continue
		}
		var used uint64
		for line := range strings.Lines(readString(file)) {
			if f := strings.Fields(line); len(f) == 2 && (f[0] == "anon" || f[0] == "shmem") {
				n, _ := strconv.ParseUint(f[1], 10, 64)
				used += n
			}
		}
		out[slot] = gb(used)
	}
	return out
}

// top finds the units using the most CPU and memory, from their cgroups, and how many
// threads each claim keeps busy.
func (c *Collector) top(now time.Time, cgroups string) ([]report.Unit, map[int]float64) {
	usage := map[string]uint64{}
	claims := map[int]float64{}
	var out []report.Unit
	for _, slice := range []string{"system.slice", "machine.slice", "user.slice", "foxcompute.slice"} {
		dirs, _ := filepath.Glob(cgroups + "/" + slice + "/*/cpu.stat")
		for _, stat := range dirs {
			dir := filepath.Dir(stat)
			var usec uint64
			for line := range strings.Lines(readString(stat)) {
				if v, ok := strings.CutPrefix(line, "usage_usec "); ok {
					usec, _ = strconv.ParseUint(strings.TrimSpace(v), 10, 64)
				}
			}
			usage[dir] = usec
			u := report.Unit{Name: filepath.Base(dir)}
			// Without the page cache, which goes away when needed
			for line := range strings.Lines(readString(dir + "/memory.stat")) {
				if v, ok := strings.CutPrefix(line, "anon "); ok {
					n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
					u.MemoryGB = gb(n)
				}
			}
			if last, ok := c.units[dir]; ok && usec >= last {
				if d := now.Sub(c.lastTime).Microseconds(); d > 0 {
					cores := float64(usec-last) / float64(d)
					u.Cores = round(cores)
					if slot := claimSlot(u.Name); slot > 0 {
						claims[slot] = math.Round(cores*1000) / 1000
					}
				}
			}
			out = append(out, u)
		}
	}
	c.units = usage
	return busiest(out), claims
}

// busiest keeps the few that matter, the busiest first.
func busiest(out []report.Unit) []report.Unit {
	out = slices.DeleteFunc(out, func(u report.Unit) bool { return u.Cores < 0.5 && u.MemoryGB < 2 })
	slices.SortFunc(out, func(a, b report.Unit) int {
		// A core weighs as much as 4 GB
		return int(10 * ((b.Cores*4 + b.MemoryGB) - (a.Cores*4 + a.MemoryGB)))
	})
	return out[:min(len(out), 8)]
}

func (c *Collector) gpus(ctx context.Context) []report.GPU {
	if g := c.nvidia(ctx); len(g) > 0 {
		return append(g, c.drmGPUs()...)
	}
	return c.drmGPUs()
}

// drmGPUs lists AMD's and Intel's GPUs. Display-only chips (a BMC's ASPEED)
// and NVIDIA's, which nvidia-smi knows more about, are left out.
func (c *Collector) drmGPUs() []report.GPU {
	var out []report.GPU
	cards, _ := filepath.Glob("/sys/class/drm/card*")
	for _, card := range cards {
		if strings.Contains(filepath.Base(card), "-") { // a connector
			continue
		}
		dev := card + "/device"
		vendor := strings.TrimPrefix(readString(dev+"/vendor"), "0x")
		device := strings.TrimPrefix(readString(dev+"/device"), "0x")
		if vendor != "1002" && vendor != "8086" {
			continue
		}
		g := report.GPU{
			PCIID:      vendor + ":" + device,
			Name:       c.pciName(vendor, device),
			VRAMGB:     gb(readUint(dev + "/mem_info_vram_total")),
			VRAMUsedGB: gb(readUint(dev + "/mem_info_vram_used")),
		}
		if drv, err := os.Readlink(dev + "/driver"); err == nil {
			g.Driver = filepath.Base(drv)
		}
		if b := readString(dev + "/gpu_busy_percent"); b != "" {
			if n, err := strconv.Atoi(b); err == nil {
				g.BusyPercent = &n
			}
		}
		out = append(out, g)
	}
	return out
}

func (c *Collector) nvidia(ctx context.Context) []report.GPU {
	if c.opt.NvidiaSMI == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, c.opt.NvidiaSMI,
		"--query-gpu=name,memory.total,memory.used,utilization.gpu", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil
	}
	return parseNvidia(string(b))
}

func parseNvidia(csv string) []report.GPU {
	var out []report.GPU
	for line := range strings.Lines(csv) {
		f := strings.Split(line, ",")
		if len(f) != 4 {
			continue
		}
		num := func(i int) float64 {
			n, _ := strconv.ParseFloat(strings.TrimSpace(f[i]), 64)
			return n
		}
		g := report.GPU{
			Name:       strings.TrimSpace(f[0]),
			Driver:     "nvidia",
			VRAMGB:     round(num(1) / 1024),
			VRAMUsedGB: round(num(2) / 1024),
		}
		if n, err := strconv.Atoi(strings.TrimSpace(f[3])); err == nil {
			g.BusyPercent = &n
		}
		out = append(out, g)
	}
	return out
}

func (c *Collector) pciName(vendor, device string) string {
	id := vendor + ":" + device
	if name, ok := c.pciNames[id]; ok {
		return name
	}
	name := id
	if f, err := os.Open(c.opt.PCIIDs); err == nil {
		defer f.Close() //nolint:errcheck
		inVendor := false
		for sc := bufio.NewScanner(f); sc.Scan(); {
			line := sc.Text()
			switch {
			case line == "" || line[0] == '#' || strings.HasPrefix(line, "\t\t"):
			case line[0] != '\t':
				inVendor = strings.HasPrefix(line, vendor+" ")
			case inVendor && strings.HasPrefix(line, "\t"+device+" "):
				name = strings.TrimSpace(line[1+len(device):])
			}
		}
	}
	c.pciNames[id] = name
	return name
}
