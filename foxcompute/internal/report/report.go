// Package report is what an agent tells the hub about the machine it runs on.
package report

import (
	"slices"
	"time"
)

type Report struct {
	Hostname string    `json:"hostname"`
	Version  string    `json:"agent_version,omitempty"`
	Time     time.Time `json:"time"`
	Meta     Meta      `json:"meta"`
	CPU      CPU       `json:"cpu"`
	Memory   Memory    `json:"memory"`
	GPUs     []GPU     `json:"gpus,omitempty"`
	Disks    []Disk    `json:"disks,omitempty"`
	System   System    `json:"system"`
	Load     Load      `json:"load"`
	Top      []Unit    `json:"top_units,omitempty"`
	Logins   []Login   `json:"logins,omitempty"`
	// ClaimMemoryGB is what the claims use, by the number of their login
	ClaimMemoryGB map[int]float64 `json:"claim_memory_gb,omitempty"`
	// ClaimCores is how many threads they kept busy since the last report
	ClaimCores map[int]float64 `json:"claim_cores,omitempty"`
}

// Meta is what the machine's config says about it, not what was measured.
type Meta struct {
	// SSH is the target to give to ssh.
	SSH string `json:"ssh,omitempty"`
	// Logins is how many claims can have one at a time, 0 if the machine makes
	// none. Number N is the user foxcompute-N, on port LoginPort+N.
	Logins    int `json:"logins,omitempty"`
	LoginPort int `json:"login_port,omitempty"`
	// CanUntrusted says that it can keep claims off its network. Whether it takes
	// such claims is up to the hub.
	CanUntrusted bool `json:"can_untrusted,omitempty"`
}

type CPU struct {
	Model      string `json:"model"`
	Vendor     string `json:"vendor,omitempty"`
	Generation string `json:"generation,omitempty"`
	Year       int    `json:"year,omitempty"`
	Arch       string `json:"arch"`
	// Emulated is what binfmt_misc hands to an emulator, in containers, too
	Emulated []string `json:"emulated_archs,omitempty" jsonschema:"other architectures whose programs and containers it runs by emulation, several times slower than a CPU that is one"`
	// Level is the x86-64 microarchitecture level (1 to 4), 0 elsewhere.
	Level    int      `json:"x86_64_level,omitempty"`
	Sockets  int      `json:"sockets"`
	Cores    int      `json:"cores"`
	Threads  int      `json:"threads"`
	MaxMHz   int      `json:"max_mhz,omitempty"`
	L3MB     float64  `json:"l3_mb,omitempty"`
	Features []string `json:"features,omitempty"`
}

// Runs says whether it runs programs of an architecture, natively or emulated.
func (c CPU) Runs(arch string) bool { return arch == c.Arch || slices.Contains(c.Emulated, arch) }

type Memory struct {
	TotalGB     float64 `json:"total_gb"`
	AvailableGB float64 `json:"available_gb"`
	SwapTotalGB float64 `json:"swap_total_gb,omitempty"`
	SwapFreeGB  float64 `json:"swap_free_gb,omitempty"`
	Type        string  `json:"type,omitempty"`
	SpeedMTs    int     `json:"speed_mts,omitempty"`
	Modules     int     `json:"modules,omitempty"`
}

type GPU struct {
	Name        string  `json:"name"`
	PCIID       string  `json:"pci_id,omitempty"`
	Driver      string  `json:"driver,omitempty"`
	VRAMGB      float64 `json:"vram_gb,omitempty"`
	VRAMUsedGB  float64 `json:"vram_used_gb,omitempty"`
	BusyPercent *int    `json:"busy_percent,omitempty"`
}

type Disk struct {
	Path    string  `json:"path"`
	FS      string  `json:"fs"`
	TotalGB float64 `json:"total_gb"`
	FreeGB  float64 `json:"free_gb"`
}

// What Platform can be.
const (
	Linux = "linux"
	MacOS = "macos"
)

type System struct {
	// Platform is empty in the reports of agents from before there was anything but Linux.
	Platform  string `json:"platform,omitempty"`
	OS        string `json:"os"`
	Kernel    string `json:"kernel"`
	Machine   string `json:"machine,omitempty"`
	VM        bool   `json:"vm"`
	KVM       bool   `json:"kvm"`
	OnBattery bool   `json:"on_battery,omitempty"`
	// BatteryPercent is the charge of its emptiest battery, nil if there is none that knows.
	BatteryPercent *int     `json:"battery_percent,omitempty"`
	Tools          []string `json:"tools,omitempty"`
	UptimeS        int64    `json:"uptime_s"`
}

type Load struct {
	Load1      float64 `json:"load1"`
	Load5      float64 `json:"load5"`
	Load15     float64 `json:"load15"`
	CPUPercent float64 `json:"cpu_percent"`
	// Pressure stall information: share of the last minute in which some task
	// was waiting for the resource.
	CPUPressure    float64 `json:"cpu_pressure_60s"`
	MemoryPressure float64 `json:"memory_pressure_60s"`
	IOPressure     float64 `json:"io_pressure_60s"`
}

// Unit is one of the systemd units using the most of the machine.
type Unit struct {
	Name     string  `json:"name"`
	Cores    float64 `json:"cores_used"`
	MemoryGB float64 `json:"memory_gb"`
}
