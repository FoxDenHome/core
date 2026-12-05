package modules

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/FoxDenHome/core/dashboard/internal/config"
	"github.com/FoxDenHome/core/dashboard/internal/rack"
)

// The Cloud Key has no SNMP agent, so everything comes from the console's
// own /api/system plus the Network app's sysinfo. Its HDD bay and battery
// are deliberately ignored: ours has neither.
type cloudKeyOptions struct {
	// Controller defaults to https://<address>.
	unifiOptions
	consoleThresholds
}

type cloudKey struct {
	opts   cloudKeyOptions
	client *unifiClient
}

func init() {
	register(Spec{
		Name:        "unifi-cloud-key-gen2-plus",
		Description: "UniFi Cloud Key Gen2 Plus (UCK-G2-PLUS), via the UniFi OS and Network APIs; HDD and battery are not reported. Options: controller, api_key_env or username_env/password_env, insecure, cpu_temp_warn/crit, mem_warn, storage_warn (percent).",
		Height:      1,
		New: newCloudKey(cloudKeyOptions{
			unifiOptions:      unifiDefaults,
			consoleThresholds: consoleDefaults,
		}),
	})
}

func newCloudKey(defaults cloudKeyOptions) func(*Env, *config.Device) (Driver, error) {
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
		return &cloudKey{opts: opts, client: client}, nil
	}
}

func (k *cloudKey) Skeleton() rack.State {
	return rack.State{
		Status: rack.StatusUnknown,
		Faceplate: []rack.Group{{ID: "leds", Kind: rack.KindLED, Label: "Status", Rows: 1, Slots: []rack.Slot{
			{ID: "console", Label: "Console", Status: rack.StatusUnknown},
			{ID: "network", Label: "Network", Status: rack.StatusUnknown},
			{ID: "internet", Label: "Internet", Status: rack.StatusUnknown},
		}}},
	}
}

func (k *cloudKey) Poll(ctx context.Context) (rack.State, error) {
	var sys uosSystem
	var info networkSysinfo
	var sysErr, infoErr error
	var wg sync.WaitGroup
	wg.Go(func() { sysErr = k.client.getJSON(ctx, "/api/system", &sys) })
	wg.Go(func() {
		infoErr = k.client.getJSON(ctx, "/proxy/network/api/s/"+k.opts.Site+"/stat/sysinfo", &info)
	})
	wg.Wait()
	if sysErr != nil {
		return rack.State{}, sysErr
	}

	st := k.Skeleton()
	c := consoleSections(sys, info, infoErr, k.opts.consoleThresholds)
	leds := st.Faceplate[0].Slots
	leds[0].Status, leds[1].Status, leds[2].Status = c.console, c.network, c.internet
	st.Sections = c.sections
	st.Summary = strings.Join(c.summary, " · ")
	st.Status = worstRow(st.Sections)
	st.Rollup()
	return st, nil
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
