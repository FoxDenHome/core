package modules

import (
	"fmt"
	"strings"
	"time"

	"github.com/FoxDenHome/core/dashboard/internal/rack"
)

// What every UniFi OS console reports about itself (/api/system), shared by
// the console modules (Cloud Key, Dream Machine).

type consoleThresholds struct {
	CPUTempWarn float64 `json:"cpu_temp_warn"`
	CPUTempCrit float64 `json:"cpu_temp_crit"`
	MemWarn     float64 `json:"mem_warn"`
	StorageWarn float64 `json:"storage_warn"`
}

var consoleDefaults = consoleThresholds{CPUTempWarn: 70, CPUTempCrit: 80, MemWarn: 90, StorageWarn: 90}

// uosSystem is the part of UniFi OS /api/system shown here.
type uosSystem struct {
	Name     string `json:"name"`
	Hardware struct {
		Name     string `json:"name"`
		Firmware string `json:"firmwareVersion"`
		Serial   string `json:"serialno"`
	} `json:"hardware"`
	UcoreVersion string    `json:"ucore_version"`
	Uptime       flexFloat `json:"uptime"`
	DeviceState  string    `json:"deviceState"`
	DeviceError  *string   `json:"deviceErrorCode"`
	HasInternet  *bool     `json:"hasInternet"`
	CPU          struct {
		// CurrentLoad is a 0..1 fraction.
		CurrentLoad *float64 `json:"currentload"`
		Temperature *float64 `json:"temperature"`
	} `json:"cpu"`
	// Memory is in KiB.
	Memory struct {
		Total     float64 `json:"total"`
		Available float64 `json:"available"`
	} `json:"memory"`
	// Storage is the internal eMMC only; the HDD bay lives in ustorage.
	Storage []struct {
		Type       string  `json:"type"`
		MountPoint string  `json:"mountPoint"`
		Size       float64 `json:"size"`
		Used       float64 `json:"used"`
	} `json:"storage"`
	Wans []struct {
		Interface string `json:"interface"`
		Type      string `json:"type"`
		Plugged   bool   `json:"plugged"`
		SpeedType string `json:"speedType"`
	} `json:"wans"`
	// Ustorage is UniFi OS' view of the drive bays (consoles that have them).
	Ustorage struct {
		Disks []struct {
			Slot    int     `json:"slot"`
			State   string  `json:"state"`
			Healthy string  `json:"healthy"`
			Model   string  `json:"model"`
			Size    float64 `json:"size"`
		} `json:"disks"`
	} `json:"ustorage"`
	Devices struct {
		UnifiOS []struct {
			MAC            string `json:"mac"`
			IsConsole      bool   `json:"isConsole"`
			FirmwareStatus string `json:"firmwareStatus"`
		} `json:"unifiOS"`
	} `json:"devices"`
	Apps struct {
		Controllers []uosApp `json:"controllers"`
		Apps        []uosApp `json:"apps"`
	} `json:"apps"`
	MAC string `json:"mac"`
}

type uosApp struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	IsInstalled     bool   `json:"isInstalled"`
	IsRunning       bool   `json:"isRunning"`
	Status          string `json:"status"`
	ControllerState string `json:"controllerStatus"`
	UpdateAvailable *struct {
		Version string `json:"version"`
	} `json:"updateAvailable"`
}

type networkSysinfo struct {
	Data []struct {
		Version         string `json:"version"`
		UpdateAvailable bool   `json:"update_available"`
	} `json:"data"`
}

// consoleResult is the system and application state of a console, plus its
// three status LEDs.
type consoleResult struct {
	sections                   []rack.Section
	summary                    []string
	console, network, internet rack.Status
}

func consoleSections(sys uosSystem, info networkSysinfo, infoErr error, th consoleThresholds) consoleResult {
	var r consoleResult
	sec := rack.Section{Title: "System"}
	sec.Add("Model", sys.Hardware.Name)
	sec.Add("Name", sys.Name)
	sec.Add("Serial", strings.ToUpper(sys.Hardware.Serial))
	fw := sys.Hardware.Firmware
	for _, d := range sys.Devices.UnifiOS {
		if d.IsConsole && strings.EqualFold(d.MAC, sys.MAC) && d.FirmwareStatus != "" && d.FirmwareStatus != "upToDate" {
			fw += " (" + d.FirmwareStatus + ")"
		}
	}
	sec.Add("UniFi OS", fw)
	sec.Add("Core", sys.UcoreVersion)
	if sys.Uptime > 0 {
		sec.Add("Uptime", formatDuration(time.Duration(float64(sys.Uptime)*float64(time.Second))))
	}
	console := rack.StatusOK
	if sys.DeviceState != "" && sys.DeviceState != "setup" {
		console = rack.StatusWarn
		sec.AddStatus("State", sys.DeviceState, console)
	}
	if sys.DeviceError != nil && *sys.DeviceError != "" {
		console = rack.StatusCrit
		sec.AddStatus("Error", *sys.DeviceError, console)
	}
	if l := sys.CPU.CurrentLoad; l != nil {
		sec.Add("CPU load", formatFloat(*l*100, "%"))
		r.summary = append(r.summary, fmt.Sprintf("cpu %.0f%%", *l*100))
	}
	if t := sys.CPU.Temperature; t != nil {
		s := tempStatus(*t, th.CPUTempWarn, th.CPUTempCrit)
		sec.AddStatus("CPU temperature", formatFloat(*t, "°C"), s)
		console = rack.Worst(console, s)
	}
	if m := sys.Memory; m.Total > 0 {
		used := (m.Total - m.Available) * 1024
		pct := used / (m.Total * 1024) * 100
		s := rack.StatusOK
		if pct >= th.MemWarn {
			s = rack.StatusWarn
		}
		sec.AddStatus("Memory", fmt.Sprintf("%s / %s (%.0f%%)", formatBytes(used), formatBytes(m.Total*1024), pct), s)
		console = rack.Worst(console, s)
		r.summary = append(r.summary, fmt.Sprintf("mem %.0f%%", pct))
	}
	for _, d := range sys.Storage {
		if d.Size <= 0 {
			continue
		}
		pct := d.Used / d.Size * 100
		s := rack.StatusOK
		if pct >= th.StorageWarn {
			s = rack.StatusWarn
		}
		label := "Storage"
		if d.Type != "" {
			label += " (" + d.Type + ")"
		}
		sec.AddStatus(label, fmt.Sprintf("%s / %s (%.0f%%)", formatSize(d.Used), formatSize(d.Size), pct), s)
		console = rack.Worst(console, s)
	}
	// A spare WAN left unplugged is normal; only losing every WAN is not.
	plugged := 0
	for _, w := range sys.Wans {
		if w.Plugged {
			plugged++
		}
	}
	for _, w := range sys.Wans {
		label := "Link " + w.Interface
		if w.Type != "" {
			label = w.Type + " (" + w.Interface + ")"
		}
		switch {
		case w.Plugged:
			sec.AddStatus(label, w.SpeedType, rack.StatusOK)
		case plugged == 0:
			sec.AddStatus(label, "unplugged", rack.StatusCrit)
			console = rack.Worst(console, rack.StatusCrit)
		default:
			sec.AddStatus(label, "unplugged", rack.StatusOff)
		}
	}
	r.console = console

	// Not reported: leave the LED dark rather than unknown.
	r.internet = rack.StatusOff
	if sys.HasInternet != nil {
		r.internet = rack.StatusOK
		text := "yes"
		if !*sys.HasInternet {
			r.internet, text = rack.StatusWarn, "no"
		}
		sec.AddStatus("Internet", text, r.internet)
	}

	apps := rack.Section{Title: "Applications"}
	r.network = rack.StatusUnknown
	for _, a := range append(sys.Apps.Controllers, sys.Apps.Apps...) {
		if !a.IsInstalled {
			continue
		}
		s := rack.StatusOK
		text := a.Version
		if !a.IsRunning {
			s, text = rack.StatusCrit, text+" · stopped"
		} else if a.Status != "" && a.Status != "ok" {
			s, text = rack.StatusWarn, text+" · "+a.Status
		}
		if a.UpdateAvailable != nil && a.UpdateAvailable.Version != "" {
			text += " (update: " + a.UpdateAvailable.Version + ")"
		}
		apps.AddStatus(titleCase(a.Name), text, s)
		if a.Name == "network" {
			r.network = s
		}
	}
	if infoErr != nil {
		r.network = rack.Worst(r.network, rack.StatusWarn)
		apps.AddStatus("Network API", infoErr.Error(), rack.StatusWarn)
	} else if len(info.Data) > 0 && info.Data[0].UpdateAvailable {
		apps.Add("Network update", "available")
	}

	r.sections = []rack.Section{sec}
	if len(apps.Rows) > 0 {
		r.sections = append(r.sections, apps)
	}
	return r
}

func tempStatus(t, warn, crit float64) rack.Status {
	switch {
	case crit > 0 && t >= crit:
		return rack.StatusCrit
	case warn > 0 && t >= warn:
		return rack.StatusWarn
	}
	return rack.StatusOK
}

// worstRow is the worst status of any row.
func worstRow(sections []rack.Section) rack.Status {
	st := rack.StatusOK
	for _, s := range sections {
		for _, r := range s.Rows {
			st = rack.Worst(st, r.Status)
		}
	}
	return st
}
