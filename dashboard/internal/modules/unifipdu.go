package modules

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/FoxDenHome/core/dashboard/internal/config"
	"github.com/FoxDenHome/core/dashboard/internal/rack"
)

// The UniFi PDU's own SNMP agent has no outlet data, so this goes through the
// UniFi Network controller instead.
type unifiPDUOptions struct {
	unifiOptions
	Outlets int `json:"outlets"`
	Rows    int `json:"rows"`
	// USB is how many of the first outlets are USB ports: a block of two
	// rows, numbered down each column.
	USB int `json:"usb"`
	// Wide is how many of the last outlets are big ones, which sit spread
	// out in a row of their own below the others. Rows is ignored then.
	Wide int `json:"wide"`
}

type unifiPDU struct {
	dev     *config.Device
	opts    unifiPDUOptions
	client  *unifiClient
	powered map[string][]string
}

func init() {
	register(Spec{
		Name:        "unifi-pdu-pro",
		Description: "UniFi USP-PDU-Pro, per-outlet power via the UniFi Network API. Options: controller, site, mac, api_key_env or username_env/password_env, insecure, outlets, rows, usb, wide.",
		Height:      2,
		// 4 USB, then 12 outlets in a row above 4 wide-spaced ones.
		New: newUnifiPDU(unifiPDUOptions{
			unifiOptions: unifiDefaults,
			Outlets:      20,
			Rows:         2,
			USB:          4,
			Wide:         4,
		}),
	})
}

func newUnifiPDU(defaults unifiPDUOptions) func(*Env, *config.Device) (Driver, error) {
	return func(env *Env, dev *config.Device) (Driver, error) {
		opts, err := decodeOptions(dev, defaults)
		if err != nil {
			return nil, err
		}
		client, err := newUnifiClient(env, opts.unifiOptions)
		if err != nil {
			return nil, fmt.Errorf("device %s: %w", dev.ID, err)
		}
		if opts.USB < 0 || opts.Wide < 0 || opts.USB+opts.Wide > opts.Outlets {
			return nil, fmt.Errorf("device %s: usb %d and wide %d don't fit %d outlets", dev.ID, opts.USB, opts.Wide, opts.Outlets)
		}
		if opts.Rows <= 0 {
			opts.Rows = 1
		}
		return &unifiPDU{dev: dev, opts: opts, client: client, powered: env.Powered[dev.ID]}, nil
	}
}

func outletSlot(i int) rack.Slot {
	return rack.Slot{ID: strconv.Itoa(i), Label: strconv.Itoa(i), Status: rack.StatusUnknown}
}

// skeletonOutlets lays out outlets 1..n like the front of the PDU: the USB
// block, then the outlets, with the wide ones in a row below the rest.
func (p *unifiPDU) skeletonOutlets(n int) []rack.Group {
	var groups []rack.Group
	usb, wide := p.opts.USB, p.opts.Wide
	if usb > 0 {
		g := rack.Group{ID: "usb", Kind: rack.KindOutlet, Label: "USB", Rows: 2, Flow: "column"}
		for i := 1; i <= usb; i++ {
			g.Slots = append(g.Slots, outletSlot(i))
		}
		groups = append(groups, g)
	}
	g := rack.Group{ID: "outlets", Kind: rack.KindOutlet, Label: "Outlets", Rows: p.opts.Rows}
	// Outlets past the configured count (a bigger model) go on the top row.
	top := n - usb - wide
	for i := usb + 1; i <= usb+top; i++ {
		g.Slots = append(g.Slots, outletSlot(i))
	}
	if wide > 0 {
		g.Rows, g.Columns = 2, max(top, 2*wide)
		// A short top row is padded, so the wide ones start on the next.
		for len(g.Slots) < g.Columns {
			g.Slots = append(g.Slots, rack.Slot{ID: fmt.Sprintf("gap%d", len(g.Slots)), Status: rack.StatusEmpty, Gap: true})
		}
		gaps := spread(g.Columns-2*wide, wide-1)
		for k := range wide {
			s := outletSlot(usb + top + 1 + k)
			s.Wide = 2
			g.Slots = append(g.Slots, s)
			if k < len(gaps) {
				for range gaps[k] {
					g.Slots = append(g.Slots, rack.Slot{ID: fmt.Sprintf("gap%d", len(g.Slots)), Status: rack.StatusEmpty, Gap: true})
				}
			}
		}
	}
	return append(groups, g)
}

// spread splits n over k spots as evenly as possible, giving the remainder
// to the spots nearest the middle so the row stays symmetric.
func spread(n, k int) []int {
	if k <= 0 {
		return nil
	}
	out := make([]int, k)
	order := make([]int, k)
	for i := range out {
		out[i], order[i] = n/k, i
	}
	off := func(i int) int { return max(2*i-(k-1), (k-1)-2*i) }
	sort.SliceStable(order, func(a, b int) bool { return off(order[a]) < off(order[b]) })
	for _, i := range order[:n%k] {
		out[i]++
	}
	return out
}

func (p *unifiPDU) Skeleton() rack.State {
	return rack.State{Status: rack.StatusUnknown, Faceplate: p.skeletonOutlets(p.opts.Outlets)}
}

var defaultOutletName = regexp.MustCompile(`^(?i:outlet) \d+$`)

// outletName is the controller's name for the outlet, unless that is only a
// placeholder: blank, "Outlet N", or the MAC of whatever it saw plugged in.
// Then it's whatever the config says this outlet powers.
func (p *unifiPDU) outletName(o unifiOutlet) string {
	name := strings.TrimSpace(o.Name)
	_, macErr := net.ParseMAC(name)
	if name == "" || macErr == nil || defaultOutletName.MatchString(name) {
		if fed := p.powered[strconv.Itoa(o.Index)]; len(fed) > 0 {
			return strings.Join(fed, ", ")
		}
	}
	if name == "" {
		name = fmt.Sprintf("Outlet %d", o.Index)
	}
	return name
}

type unifiOutlet struct {
	Index       int       `json:"index"`
	Name        string    `json:"name"`
	RelayState  bool      `json:"relay_state"`
	HasMetering *bool     `json:"has_metering"`
	Power       flexFloat `json:"outlet_power"`
	Voltage     flexFloat `json:"outlet_voltage"`
	Current     flexFloat `json:"outlet_current"`
	PowerFactor flexFloat `json:"outlet_power_factor"`
}

// The controller's device state enum.
var unifiDeviceStates = map[int]string{
	0:  "disconnected",
	1:  "connected",
	2:  "pending adoption",
	3:  "firmware mismatch",
	4:  "upgrading",
	5:  "provisioning",
	6:  "heartbeat missed",
	7:  "adopting",
	8:  "deleting",
	9:  "inform error",
	10: "adoption failed",
	11: "isolated",
}

type unifiDevice struct {
	Name        string        `json:"name"`
	Model       string        `json:"model"`
	Version     string        `json:"version"`
	State       int           `json:"state"`
	Uptime      flexFloat     `json:"uptime"`
	Outlets     []unifiOutlet `json:"outlet_table"`
	TotalPower  flexFloat     `json:"outlet_ac_power_consumption"`
	PowerBudget flexFloat     `json:"outlet_ac_power_budget"`
}

func (p *unifiPDU) Poll(ctx context.Context) (rack.State, error) {
	var d unifiDevice
	if err := p.client.device(ctx, &d); err != nil {
		return rack.State{}, err
	}

	outlets := d.Outlets
	sort.Slice(outlets, func(i, j int) bool { return outlets[i].Index < outlets[j].Index })
	n := max(len(outlets), p.opts.Outlets)
	st := rack.State{Status: rack.StatusOK, Faceplate: p.skeletonOutlets(n)}
	var sum float64
	table := rack.Section{Title: "Outlets"}
	for _, o := range outlets {
		slot := st.FindSlot(strconv.Itoa(o.Index))
		if slot == nil {
			continue
		}
		name := p.outletName(o)
		metered := o.HasMetering == nil || *o.HasMetering
		sec := rack.Section{Title: name}
		sec.Add("Outlet", strconv.Itoa(o.Index))
		if o.RelayState {
			slot.Status = rack.StatusOK
			sec.AddStatus("Relay", "on", rack.StatusOK)
		} else {
			slot.Status = rack.StatusOff
			sec.AddStatus("Relay", "off", rack.StatusOff)
		}
		row := "off"
		if o.RelayState {
			row = "on"
		}
		if metered {
			w := float64(o.Power)
			sum += w
			slot.Value = formatFloat(w, "W")
			slot.Power = rack.Watts(w)
			sec.Add("Power", fmt.Sprintf("%.1f W", w))
			sec.Add("Current", fmt.Sprintf("%.2f A", float64(o.Current)))
			sec.Add("Voltage", fmt.Sprintf("%.1f V", float64(o.Voltage)))
			if o.PowerFactor > 0 {
				sec.Add("Power factor", fmt.Sprintf("%.2f", float64(o.PowerFactor)))
			}
			row = fmt.Sprintf("%s · %.1f W", row, w)
		}
		slot.Label = strconv.Itoa(o.Index)
		slot.Sections = []rack.Section{sec}
		table.AddStatus(fmt.Sprintf("%d %s", o.Index, name), row, slot.Status)
	}

	total := float64(d.TotalPower)
	if total == 0 {
		total = sum
	}
	info := rack.Section{Title: "PDU"}
	val := fmt.Sprintf("%.0f W", total)
	if d.PowerBudget > 0 {
		val += fmt.Sprintf(" / %.0f W", float64(d.PowerBudget))
	}
	info.Add("Total power", val)
	info.Add("Model", d.Model)
	info.Add("Firmware", d.Version)
	if d.Uptime > 0 {
		info.Add("Uptime", formatDuration(time.Duration(d.Uptime)*time.Second))
	}
	if d.State != 1 {
		info.AddStatus("Controller state", enumText(unifiDeviceStates, d.State), rack.StatusWarn)
		st.Status = rack.StatusWarn
	}

	st.Sections = []rack.Section{info, table}
	st.Summary = fmt.Sprintf("%.0f W", total)
	st.Rollup()
	return st, nil
}
