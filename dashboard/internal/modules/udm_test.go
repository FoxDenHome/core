package modules

import (
	"encoding/json"
	"testing"

	"github.com/FoxDenHome/core/dashboard/internal/rack"
)

func mustJSON(t *testing.T, s string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(s), out); err != nil {
		t.Fatal(err)
	}
}

func findRow(t *testing.T, sections []rack.Section, key string) rack.Row {
	t.Helper()
	for _, s := range sections {
		for _, r := range s.Rows {
			if r.Key == key {
				return r
			}
		}
	}
	t.Fatalf("no row %q in %+v", key, sections)
	return rack.Row{}
}

// A spare WAN without a cable is off, not critical, while another WAN is up.
func TestConsoleSpareWANIsOff(t *testing.T) {
	var sys uosSystem
	mustJSON(t, `{"wans": [
		{"interface": "eth8", "type": "WAN", "plugged": true},
		{"interface": "eth9", "type": "WAN2", "plugged": false}]}`, &sys)
	c := consoleSections(sys, networkSysinfo{}, nil, consoleDefaults)
	if r := findRow(t, c.sections, "WAN2 (eth9)"); r.Status != rack.StatusOff {
		t.Fatalf("spare WAN: %+v", r)
	}

	mustJSON(t, `{"wans": [
		{"interface": "eth8", "type": "WAN", "plugged": false},
		{"interface": "eth9", "type": "WAN2", "plugged": false}]}`, &sys)
	c = consoleSections(sys, networkSysinfo{}, nil, consoleDefaults)
	if r := findRow(t, c.sections, "WAN (eth8)"); r.Status != rack.StatusCrit {
		t.Fatalf("no WAN plugged: %+v", r)
	}
}

func TestUDMPortsAndBays(t *testing.T) {
	d := &udm{opts: udmOptions{Bays: 2}, groups: []udmGroup{
		{opts: udmPortGroup{Label: "WAN · SFP+", Rows: 2}, indices: []int{gapPort, 11, 9, 10}, labels: []string{"-", "SFP+ 2", "WAN", "SFP+ 1"}},
	}}
	var dev udmDevice
	mustJSON(t, `{"port_table": [
		{"port_idx": 9, "name": "2.5GE", "up": true, "speed": 1000, "full_duplex": true, "is_uplink": true},
		{"port_idx": 10, "name": "SFP+ 1", "up": false},
		{"port_idx": 11, "name": "SFP+ 2", "up": true, "speed": 10000, "full_duplex": true}]}`, &dev)
	var sys uosSystem
	mustJSON(t, `{"ustorage": {"disks": [
		{"slot": 1, "state": "nodisk"},
		{"slot": 2, "state": "normal", "healthy": "poor", "model": "X"}]}}`, &sys)

	st := d.Skeleton()
	d.fillPorts(&st, dev)
	d.fillBays(&st, sys)

	ports, bays := st.Faceplate[1].Slots, st.Faceplate[2].Slots
	gap, sfp2, wan, sfp1 := ports[0], ports[1], ports[2], ports[3]
	if !gap.Gap || gap.Status != rack.StatusEmpty || gap.Sections != nil {
		t.Fatalf("gap: %+v", gap)
	}
	if wan.Status != rack.StatusOK || wan.Value != formatSpeed(1000) {
		t.Fatalf("WAN: %+v", wan)
	}
	if sfp1.Status != rack.StatusOff || sfp2.Status != rack.StatusOK {
		t.Fatalf("SFP+: %+v %+v", sfp1, sfp2)
	}
	if bays[0].Status != rack.StatusEmpty || bays[1].Status != rack.StatusCrit {
		t.Fatalf("bays: %+v", bays)
	}
}
