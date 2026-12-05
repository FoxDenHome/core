package modules

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/FoxDenHome/core/dashboard/internal/config"
	"github.com/FoxDenHome/core/dashboard/internal/rack"
)

// A UniFi Dream Machine: a console (UniFi OS /api/system) that is also the
// gateway, so its front ports come from the Network app's own device entry
// (stat/device/<mac>, the console's MAC unless mac is set). Its drive bays
// come from UniFi OS' ustorage.
type udmOptions struct {
	// Controller defaults to https://<address>.
	unifiOptions
	consoleThresholds
	// Ports are the front ports by the Network app's port_idx, in groups.
	Ports []udmPortGroup `json:"ports"`
	Bays  int            `json:"bays"`
}

type udmPortGroup struct {
	Label string `json:"label"`
	// Ports are port_idx values with brace ranges, e.g. "{1..8}", filling
	// the rows left to right from the top. "-" leaves a gap.
	Ports string `json:"ports"`
	// Labels optionally overrides the printed labels, same expansion.
	Labels string `json:"labels"`
	Rows   int    `json:"rows"`
}

type udm struct {
	opts   udmOptions
	client *unifiClient
	groups []udmGroup

	mu  sync.Mutex
	mac string // the console's, once known
}

// gapPort marks a gap in a port group; the Network app counts from 1.
const gapPort = 0

type udmGroup struct {
	opts    udmPortGroup
	indices []int
	labels  []string
}

func init() {
	register(Spec{
		Name:        "unifi-dream-machine-pro-max",
		Description: "UniFi Dream Machine Pro Max (UDM-Pro-Max): 8 RJ45, 2.5G RJ45 WAN, 2 SFP+, 2 drive bays, laid out like the front panel. System from UniFi OS, ports from the Network app. Options: controller, mac, api_key_env or username_env/password_env, insecure, ports [{label, ports, labels, rows}], bays, cpu_temp_warn/crit, mem_warn, storage_warn.",
		Height:      1,
		New: newUDM(udmOptions{
			unifiOptions:      unifiDefaults,
			consoleThresholds: consoleDefaults,
			Ports: []udmPortGroup{
				// Odd ports on top, like the front panel
				{Label: "RJ45", Ports: "1,3,5,7,2,4,6,8", Rows: 2},
				// SFP+ 2 above SFP+ 1, the WAN port next to SFP+ 1
				{Label: "WAN · SFP+", Ports: "-,11,9,10", Labels: "-,SFP+ 2,WAN,SFP+ 1", Rows: 2},
			},
			Bays: 2,
		}),
	})
}

func newUDM(defaults udmOptions) func(*Env, *config.Device) (Driver, error) {
	return func(env *Env, dev *config.Device) (Driver, error) {
		opts, err := decodeOptions(dev, defaults)
		if err != nil {
			return nil, err
		}
		if opts.Controller == "" && dev.Address != "" {
			opts.Controller = "https://" + dev.Address
		}
		client, err := newUnifiConsole(env, opts.unifiOptions)
		if err != nil {
			return nil, fmt.Errorf("device %s: %w", dev.ID, err)
		}
		d := &udm{opts: opts, client: client, mac: strings.ToLower(opts.MAC)}
		for i, g := range opts.Ports {
			var idx []int
			for _, p := range expand(g.Ports) {
				if p == "-" {
					idx = append(idx, gapPort)
					continue
				}
				n, err := strconv.Atoi(p)
				if err != nil {
					return nil, fmt.Errorf("device %s: port group %d: %q is no port index", dev.ID, i, p)
				}
				idx = append(idx, n)
			}
			labels := expand(g.Labels)
			if g.Labels == "" {
				labels = expand(g.Ports)
			}
			if len(idx) == 0 || len(labels) != len(idx) {
				return nil, fmt.Errorf("device %s: port group %d has %d ports and %d labels", dev.ID, i, len(idx), len(labels))
			}
			if g.Rows <= 0 {
				g.Rows = 1
			}
			d.groups = append(d.groups, udmGroup{opts: g, indices: idx, labels: labels})
		}
		return d, nil
	}
}

func (d *udm) Skeleton() rack.State {
	st := rack.State{Status: rack.StatusUnknown}
	st.Faceplate = append(st.Faceplate, rack.Group{ID: "leds", Kind: rack.KindLED, Label: "Status", Rows: 1, Slots: []rack.Slot{
		{ID: "console", Label: "Console", Status: rack.StatusUnknown},
		{ID: "network", Label: "Network", Status: rack.StatusUnknown},
		{ID: "internet", Label: "Internet", Status: rack.StatusUnknown},
	}})
	for gi, g := range d.groups {
		group := rack.Group{ID: fmt.Sprintf("ports%d", gi), Kind: rack.KindPort, Label: g.opts.Label, Rows: g.opts.Rows}
		for i, idx := range g.indices {
			if idx == gapPort {
				group.Slots = append(group.Slots, rack.Slot{ID: fmt.Sprintf("gap%d", i), Status: rack.StatusEmpty, Gap: true})
				continue
			}
			group.Slots = append(group.Slots, rack.Slot{ID: strconv.Itoa(idx), Label: g.labels[i], Status: rack.StatusUnknown})
		}
		st.Faceplate = append(st.Faceplate, group)
	}
	if d.opts.Bays > 0 {
		bays := rack.Group{ID: "bays", Kind: rack.KindBay, Label: "Drive bays", Rows: 1}
		for i := 1; i <= d.opts.Bays; i++ {
			bays.Slots = append(bays.Slots, rack.Slot{ID: strconv.Itoa(i), Label: fmt.Sprintf("Bay %d", i), Status: rack.StatusUnknown})
		}
		st.Faceplate = append(st.Faceplate, bays)
	}
	return st
}

// udmDevice is the part of the gateway's stat/device entry shown here.
type udmDevice struct {
	Ports []struct {
		Index    int    `json:"port_idx"`
		Name     string `json:"name"`
		Up       bool   `json:"up"`
		Enable   *bool  `json:"enable"`
		Speed    int64  `json:"speed"`
		Media    string `json:"media"`
		Uplink   bool   `json:"is_uplink"`
		Duplex   bool   `json:"full_duplex"`
		RxErrors uint64 `json:"rx_errors"`
		TxErrors uint64 `json:"tx_errors"`
	} `json:"port_table"`
	Temperatures []struct {
		Name  string  `json:"name"`
		Type  string  `json:"type"`
		Value float64 `json:"value"`
	} `json:"temperatures"`
}

func (d *udm) Poll(ctx context.Context) (rack.State, error) {
	var sys uosSystem
	var info networkSysinfo
	var sysErr, infoErr error
	var wg sync.WaitGroup
	wg.Go(func() { sysErr = d.client.getJSON(ctx, "/api/system", &sys) })
	wg.Go(func() {
		infoErr = d.client.getJSON(ctx, "/proxy/network/api/s/"+d.opts.Site+"/stat/sysinfo", &info)
	})
	wg.Wait()
	if sysErr != nil {
		return rack.State{}, sysErr
	}

	d.mu.Lock()
	if d.mac == "" {
		d.mac = strings.ToLower(sys.MAC)
	}
	mac := d.mac
	d.mu.Unlock()
	var dev udmDevice
	devErr := d.deviceByMAC(ctx, mac, &dev)

	st := d.Skeleton()
	c := consoleSections(sys, info, infoErr, d.opts.consoleThresholds)
	leds := st.Faceplate[0].Slots
	leds[0].Status, leds[1].Status, leds[2].Status = c.console, c.network, c.internet
	st.Sections = c.sections

	if devErr != nil {
		// The ports stay unknown; the console itself is still fine
		st.Sections = append(st.Sections, rack.Section{Title: "Ports", Rows: []rack.Row{{Key: "Network app", Value: devErr.Error(), Status: rack.StatusWarn}}})
	} else {
		d.fillPorts(&st, dev)
		if temps := d.temperatures(dev); len(temps.Rows) > 0 {
			st.Sections = append(st.Sections, temps)
		}
	}
	d.fillBays(&st, sys)

	st.Status = worstRow(st.Sections)
	for _, g := range st.Faceplate[1:] {
		for _, s := range g.Slots {
			st.Status = rack.Worst(st.Status, s.Status)
		}
	}
	st.Summary = strings.Join(c.summary, " · ")
	st.Rollup()
	return st, nil
}

// deviceByMAC reads the Network app's entry for mac.
func (d *udm) deviceByMAC(ctx context.Context, mac string, out *udmDevice) error {
	if mac == "" {
		return fmt.Errorf("the console reported no MAC; set mac")
	}
	return d.client.deviceByMAC(ctx, mac, out)
}

func (d *udm) fillPorts(st *rack.State, dev udmDevice) {
	byIdx := map[int]int{}
	for i, p := range dev.Ports {
		byIdx[p.Index] = i
	}
	for gi := range d.groups {
		group := &st.Faceplate[1+gi]
		for si := range group.Slots {
			slot := &group.Slots[si]
			if slot.Gap {
				continue
			}
			idx, _ := strconv.Atoi(slot.ID)
			i, ok := byIdx[idx]
			if !ok {
				slot.Status = rack.StatusEmpty
				slot.Sections = []rack.Section{{Title: slot.Label, Rows: []rack.Row{{Key: "Port", Value: "not reported"}}}}
				continue
			}
			p := dev.Ports[i]
			sec := rack.Section{Title: p.Name}
			if p.Media != "" {
				sec.Add("Media", p.Media)
			}
			switch {
			case p.Enable != nil && !*p.Enable:
				slot.Status = rack.StatusOff
				sec.AddStatus("State", "disabled", rack.StatusOff)
			case p.Up:
				slot.Status = rack.StatusOK
				slot.Value = formatSpeed(p.Speed)
				sec.AddStatus("State", "up", rack.StatusOK)
				speed := formatSpeed(p.Speed)
				if !p.Duplex {
					speed += " half duplex"
				}
				sec.Add("Speed", speed)
			default:
				slot.Status = rack.StatusOff
				sec.AddStatus("State", "down", rack.StatusOff)
			}
			if p.Uplink {
				sec.Add("Role", "WAN uplink")
			}
			sec.Add("Errors rx/tx", fmt.Sprintf("%d / %d", p.RxErrors, p.TxErrors))
			slot.Sections = []rack.Section{sec}
		}
	}
}

func (d *udm) temperatures(dev udmDevice) rack.Section {
	sec := rack.Section{Title: "Temperatures"}
	for _, t := range dev.Temperatures {
		if t.Type == "cpu" {
			continue // System shows it, against the thresholds
		}
		sec.Add(t.Name, formatFloat(t.Value, "°C"))
	}
	return sec
}

func (d *udm) fillBays(st *rack.State, sys uosSystem) {
	if d.opts.Bays <= 0 {
		return
	}
	bays := &st.Faceplate[len(st.Faceplate)-1]
	for si := range bays.Slots {
		slot := &bays.Slots[si]
		slot.Status = rack.StatusEmpty
		slot.Sections = []rack.Section{{Title: slot.Label, Rows: []rack.Row{{Key: "Disk", Value: "none"}}}}
		for _, disk := range sys.Ustorage.Disks {
			if strconv.Itoa(disk.Slot) != slot.ID || disk.State == "nodisk" || disk.State == "" {
				continue
			}
			sec := rack.Section{Title: slot.Label}
			if disk.Model != "" {
				sec.Add("Model", disk.Model)
			}
			if disk.Size > 0 {
				sec.Add("Size", formatSize(disk.Size))
			}
			sec.Add("State", disk.State)
			slot.Status = rack.StatusOK
			if disk.Healthy != "" && disk.Healthy != "good" {
				slot.Status = rack.StatusCrit
			}
			sec.AddStatus("Health", disk.Healthy, slot.Status)
			slot.Sections = []rack.Section{sec}
		}
	}
}
