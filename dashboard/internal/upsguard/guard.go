// Package upsguard powers UniFi OS consoles off when a UPS UniFi doesn't know
// runs low, the way a UniFi UPS would.
package upsguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"sync"
	"time"

	"github.com/FoxDenHome/core/dashboard/internal/snmp"
)

// UPS-MIB (RFC 1628)
const (
	oidBatteryStatus    = "1.3.6.1.2.1.33.1.2.1.0"
	oidSecondsOnBattery = "1.3.6.1.2.1.33.1.2.2.0"
	oidMinutesRemaining = "1.3.6.1.2.1.33.1.2.3.0"
	oidChargeRemaining  = "1.3.6.1.2.1.33.1.2.4.0"
	oidOutputSource     = "1.3.6.1.2.1.33.1.4.1.0"

	batteryDepleted = 4
	sourceBattery   = 5
)

// Duration is a time.Duration written like "5m" in JSON.
type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	*d = Duration(v)
	return err
}

// Reading is the state of the UPS.
type Reading struct {
	OnBattery bool
	Depleted  bool
	// For is how long it has been on battery.
	For time.Duration
	// Runtime is the estimated runtime left, if HasRuntime.
	Runtime    time.Duration
	HasRuntime bool
	// Charge is the battery charge in percent, if HasCharge.
	Charge    int
	HasCharge bool
}

// ReadUPS polls the UPS over SNMP.
func ReadUPS(ctx context.Context, address, community string) (Reading, error) {
	c, err := snmp.Dial(ctx, address, community)
	if err != nil {
		return Reading{}, err
	}
	defer c.Close()
	v, err := c.Get(oidBatteryStatus, oidSecondsOnBattery, oidMinutesRemaining, oidChargeRemaining, oidOutputSource)
	if err != nil {
		return Reading{}, err
	}
	source, ok := v.Int(oidOutputSource)
	if !ok {
		return Reading{}, errors.New("the UPS doesn't report its output source")
	}
	status, _ := v.Int(oidBatteryStatus)
	seconds, _ := v.Int(oidSecondsOnBattery)
	minutes, hasRuntime := v.Int(oidMinutesRemaining)
	charge, hasCharge := v.Int(oidChargeRemaining)
	return Reading{
		OnBattery:  source == sourceBattery,
		Depleted:   status == batteryDepleted,
		For:        time.Duration(seconds) * time.Second,
		Runtime:    time.Duration(minutes) * time.Minute,
		HasRuntime: hasRuntime,
		Charge:     int(charge),
		HasCharge:  hasCharge,
	}, nil
}

// due says why the console should shut down now, or "".
func (c *Console) due(r Reading) string {
	switch {
	case !r.OnBattery:
		return ""
	case r.Depleted:
		return "battery depleted"
	case c.OnBattery > 0 && r.For >= time.Duration(c.OnBattery):
		return fmt.Sprintf("on battery for %s", r.For)
	case r.HasRuntime && r.Runtime <= time.Duration(c.Runtime):
		return fmt.Sprintf("%s of runtime left", r.Runtime)
	}
	return ""
}

// Remote is what Guard needs of Client.
type Remote interface {
	Ping(ctx context.Context, con *Console) error
	Shutdown(ctx context.Context, con *Console, dryRun bool) error
}

// Guard watches the UPS and shuts the consoles down, in their order.
type Guard struct {
	Read     func(context.Context) (Reading, error)
	Remote   Remote
	Consoles []*Console
	Poll     time.Duration
	Ping     time.Duration
	// Confirm is how many readings in a row must agree before a shutdown.
	Confirm int
	// Restorer turns consoles back on afterwards, if set.
	Restorer *Restorer

	// Per console: readings in a row it was due, and whether it was told.
	// Only Step uses these.
	due  map[string]int
	told map[string]bool

	mu        sync.Mutex
	reachable bool
	onBattery bool
	last      Reading
	// lineSince is since when it's on line power, zero if not or unknown.
	lineSince time.Time
	paired    map[string]bool
}

// Step takes one reading and acts on it. Without a reading nothing is ever
// shut down: the UPS or its network card may just be restarting.
func (g *Guard) Step(ctx context.Context) {
	if g.due == nil {
		g.due, g.told = map[string]int{}, map[string]bool{}
	}
	rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	r, err := g.Read(rctx)
	cancel()

	g.mu.Lock()
	wasReachable, wasOnBattery := g.reachable, g.onBattery
	g.reachable = err == nil
	if err == nil {
		g.onBattery = r.OnBattery
		g.last = r
	}
	if err != nil || r.OnBattery {
		g.lineSince = time.Time{}
	} else if g.lineSince.IsZero() {
		g.lineSince = time.Now()
	}
	g.mu.Unlock()

	if err != nil {
		clear(g.due)
		if wasReachable {
			log.Printf("can't read the UPS: %v", err)
		}
		return
	}
	if !wasReachable {
		log.Print("reading the UPS")
	}
	if r.OnBattery != wasOnBattery {
		log.Printf("on battery: %t (runtime left: %s)", r.OnBattery, r.Runtime)
	}
	if !r.OnBattery {
		clear(g.due)
		clear(g.told)
		return
	}

	for _, con := range g.Consoles {
		reason := con.due(r)
		if reason == "" {
			g.due[con.Name] = 0
			continue
		}
		g.due[con.Name]++
		if g.told[con.Name] || g.due[con.Name] < g.Confirm {
			continue
		}
		log.Printf("shutting down %s: %s", con.Name, reason)
		// Short, so an unreachable console doesn't hold up the next one
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := g.Remote.Shutdown(sctx, con, false)
		cancel()
		if err != nil {
			log.Printf("shutting down %s failed, trying again: %v", con.Name, err)
			continue
		}
		g.told[con.Name] = true
		if g.Restorer != nil {
			g.Restorer.Down(con)
		}
	}
}

// CheckPairings pings every console.
func (g *Guard) CheckPairings(ctx context.Context) {
	for _, con := range g.Consoles {
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := g.Remote.Ping(pctx, con)
		cancel()
		g.mu.Lock()
		was, known := g.paired[con.Name]
		if g.paired == nil {
			g.paired = map[string]bool{}
		}
		g.paired[con.Name] = err == nil
		g.mu.Unlock()
		switch {
		case err != nil && (was || !known):
			log.Printf("%s can't be shut down: %v", con.Name, err)
		case err == nil && !was:
			log.Printf("%s is paired", con.Name)
		}
	}
}

// Run polls until ctx is done.
func (g *Guard) Run(ctx context.Context) {
	var wg sync.WaitGroup
	// Apart, so that slow pings never delay a shutdown
	wg.Go(func() { every(ctx, g.Ping, g.CheckPairings) })
	if g.Restorer != nil {
		wg.Go(func() { every(ctx, g.Ping, g.Restorer.CheckOutlets) })
		wg.Go(func() { every(ctx, g.Poll, g.restore) })
	}
	every(ctx, g.Poll, g.Step)
	wg.Wait()
}

func (g *Guard) restore(ctx context.Context) {
	g.mu.Lock()
	lineSince, last := g.lineSince, g.last
	g.mu.Unlock()
	g.Restorer.Step(ctx, time.Now(), lineSince, last)
}

func every(ctx context.Context, interval time.Duration, f func(context.Context)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		f(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// WriteMetrics writes the state in Prometheus' text format.
func (g *Guard) WriteMetrics(w io.Writer) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	num := map[bool]int{true: 1}
	if _, err := fmt.Fprintf(w, "# TYPE upsguard_ups_reachable gauge\nupsguard_ups_reachable %d\n"+
		"# TYPE upsguard_on_battery gauge\nupsguard_on_battery %d\n"+
		"# TYPE upsguard_console_paired gauge\n", num[g.reachable], num[g.onBattery]); err != nil {
		return err
	}
	for _, con := range g.Consoles {
		if paired, ok := g.paired[con.Name]; ok {
			if _, err := fmt.Fprintf(w, "upsguard_console_paired{console=%q} %d\n", con.Name, num[paired]); err != nil {
				return err
			}
		}
	}
	if g.Restorer != nil {
		return g.Restorer.WriteMetrics(w)
	}
	return nil
}
