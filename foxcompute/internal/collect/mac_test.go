package collect

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

// In the format of macOS's tools, with numbers that are easy to check.
var macOutput = map[string]string{
	"sysctl": `hw.memsize: 17179869184
hw.physicalcpu: 8
hw.logicalcpu: 8
hw.packages: 1
hw.model: MacBookPro17,1
machdep.cpu.brand_string: Apple M1
kern.osproductversion: 26.2
kern.osrelease: 25.2.0
kern.boottime: { sec = 1798000000, usec = 123 } Tue Dec 22 21:46:40 2026
kern.hv_vmm_present: 0
vm.loadavg: { 1.50 2.25 3.00 }
vm.swapusage: total = 2048.00M  used = 512.00M  free = 1536.00M  (encrypted)
`,
	"vm_stat": `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                               10000.
Pages active:                            300000.
Pages inactive:                          290000.
Pages speculative:                         1000.
Pages throttled:                              0.
Pages wired down:                         65536.
Pages purgeable:                          10000.
"Translation faults":                 999999999.
File-backed pages:                       200000.
Anonymous pages:                         206608.
Pages stored in compressor:              500000.
Pages occupied by compressor:             65536.
`,
	"top": `Processes: 400 total, 2 running, 398 sleeping, 2000 threads
CPU usage: 50.0% user, 40.0% sys, 10.0% idle

Processes: 400 total, 3 running, 397 sleeping, 2001 threads
CPU usage: 20.5% user, 5.25% sys, 74.25% idle

PID    UID   %CPU  MEM
900    60802 150.0 1536M+
901    60802 50.0  512M
902    60800 90.0  1G
903    501   90.0  1G
`,
	"ps": ` 150.0 1048576 clang
  50.0 1048576 clang
   0.1 3145728 Google Chrome Helper
   0.0    1000 launchd
`,
	"pmset": "Now drawing from 'Battery Power'\n -InternalBattery-0 (id=1)\t80%; discharging; 5:00 remaining present: true\n",
	"ioreg": `+-o AGXAcceleratorG13G  <class AGXAcceleratorG13G>
    "PerformanceStatistics" = {"Tiler Utilization %"=3,"Device Utilization %"=42,"Renderer Utilization %"=4}
`,
}

func TestCollectMac(t *testing.T) {
	c := New(Options{Disks: []string{"/"}, ClaimUIDs: 60800})
	c.run = func(_ context.Context, name string, _ ...string) string { return macOutput[filepath.Base(name)] }
	r := c.collectMac(context.Background(), time.Unix(1798003600, 0))
	if r.CPU.Model != "Apple M1" || r.CPU.Year != 2020 || r.CPU.Threads != 8 || r.CPU.Cores != 8 || r.CPU.Sockets != 1 {
		t.Errorf("CPU: %+v", r.CPU)
	}
	// 196608 anonymous that aren't purgeable, and twice 65536: 5 GB
	if m := r.Memory; m.TotalGB != 16 || m.AvailableGB != 11 || m.SwapTotalGB != 2 || m.SwapFreeGB != 1.5 {
		t.Errorf("memory: %+v", m)
	}
	if s := r.System; s.Platform != report.MacOS || s.OS != "macOS 26.2" || s.Kernel != "25.2.0" || s.UptimeS != 3600 || !s.OnBattery || s.VM || s.KVM {
		t.Errorf("system: %+v", s)
	}
	if l := r.Load; l.CPUPercent != 25.8 || l.Load1 != 1.5 || l.Load5 != 2.25 || l.Load15 != 3 {
		t.Errorf("load: %+v", l)
	}
	if len(r.Top) != 2 || r.Top[0] != (report.Unit{Name: "clang", Cores: 2, MemoryGB: 2}) || r.Top[1].Name != "Google Chrome Helper" {
		t.Errorf("top: %+v", r.Top)
	}
	if len(r.ClaimCores) != 1 || r.ClaimCores[2] != 2 || r.ClaimMemoryGB[2] != 2 {
		t.Errorf("claims: %v cores, %v GB", r.ClaimCores, r.ClaimMemoryGB)
	}
	if len(r.GPUs) != 1 || r.GPUs[0].Name != "Apple M1 GPU" || *r.GPUs[0].BusyPercent != 42 {
		t.Errorf("GPUs: %+v", r.GPUs)
	}
	if len(r.Disks) != 1 || r.Disks[0].FS != "apfs" || r.Disks[0].TotalGB == 0 {
		t.Errorf("disks: %+v", r.Disks)
	}
}

func TestMacBattery(t *testing.T) {
	if on, p := macBattery("Now drawing from 'AC Power'\n", ""); on || p != nil {
		t.Errorf("without one: %v, %v", on, p)
	}
	if on, p := macBattery("Now drawing from 'AC Power'\n -InternalBattery-0 (id=1)\t29%; charging; 1:00 remaining present: true\n", "      \"Voltage\" = 12034\n"); on || p == nil || *p != 29 {
		t.Errorf("charging: %v, %v", on, p)
	}
	if on, p := macBattery(macOutput["pmset"], ""); !on || p == nil || *p != 80 {
		t.Errorf("unplugged: %v, %v", on, p)
	}
	if on, p := macBattery("Now drawing from 'AC Power'\n -InternalBattery-0 (id=1)\t1%; charging; 0:00 remaining present: true\n", "      \"Voltage\" = 0\n"); on || p != nil {
		t.Errorf("taken out: %v, %v", on, p)
	}
}

// Nothing it runs has to work.
func TestCollectMacWithoutOutput(t *testing.T) {
	c := New(Options{})
	c.run = func(context.Context, string, ...string) string { return "" }
	if r := c.collectMac(context.Background(), time.Now()); r.System.OnBattery || r.Load.CPUPercent != 0 || r.Memory.AvailableGB != 0 || len(r.GPUs) != 0 {
		t.Errorf("%+v", r)
	}
}
