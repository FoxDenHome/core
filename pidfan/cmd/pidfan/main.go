// pidfan is a fan control daemon: PID loops hold temperatures at their targets with as
// little fan as that takes. See README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/pidfan/internal/control"
	"github.com/FoxDenHome/core/pidfan/internal/notify"
	"github.com/FoxDenHome/core/pidfan/internal/output"
	"github.com/FoxDenHome/core/pidfan/internal/sensor"
)

// resend is how often a duty that didn't change is set again: OpenLinkHub forgets it when
// it restarts, and the EC takes its fans back when the laptop wakes up.
const resend = 5 * time.Second

// logStep is the change of duty (%) worth a line in the log.
const logStep = 10

type zone struct {
	*control.Zone
	config zoneConfig
	duty   float64
	sentAt time.Time
	logged float64
	failed bool
}

type daemon struct {
	config *config
	dryRun bool
	trace  bool
	hwmon  sensor.Hwmon
	ec     output.CrosEC
	zones  []*zone
}

func newDaemon(c *config) *daemon {
	d := &daemon{
		config: c,
		hwmon:  sensor.Hwmon{Root: "/sys/class/hwmon"},
		ec:     output.CrosEC{Path: "/dev/cros_ec"},
	}
	for _, z := range c.Zones {
		d.zones = append(d.zones, &zone{Zone: control.NewZone(z.ZoneConfig), config: z, logged: -logStep})
	}
	return d
}

func (d *daemon) read(name string) (float64, error) {
	kind, rest, _ := strings.Cut(name, ":")
	switch kind {
	case "hwmon":
		return d.hwmon.Read(rest)
	case "openlinkhub":
		return d.config.OpenLinkHub.Read(rest)
	}
	return 0, fmt.Errorf("unknown sensor %s", name)
}

func (d *daemon) set(ctx context.Context, z *zone, duty float64) error {
	if d.dryRun {
		return nil
	}
	if z.config.CrosEC {
		return d.ec.Set(duty)
	}
	return d.config.OpenLinkHub.Set(ctx, z.config.OpenLinkHub, duty)
}

func (d *daemon) update(ctx context.Context, elapsed time.Duration) {
	if d.config.OpenLinkHub != nil {
		d.config.OpenLinkHub.Refresh(ctx)
	}
	for _, z := range d.zones {
		duty, errs := z.Update(d.read, elapsed)
		for _, err := range errs {
			log.Print(err)
		}
		if d.trace {
			log.Print(z)
		} else if diff := duty - z.logged; diff >= logStep || diff <= -logStep {
			log.Print(z)
			z.logged = duty
		}
		if duty == z.duty && !z.failed && time.Since(z.sentAt) < resend {
			continue
		}
		err := d.set(ctx, z, duty)
		if err != nil && !z.failed {
			log.Printf("zone %s: can't set the duty, retrying: %v", z.Name, err)
		} else if err == nil && z.failed {
			log.Printf("zone %s: set the duty again", z.Name)
		}
		z.failed, z.duty, z.sentAt = err != nil, duty, time.Now()
	}
}

// failsafe leaves the fans in a state that is fine without us: with the EC, or at the
// zone's failsafe duty.
func (d *daemon) failsafe() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var errs []error
	for _, z := range d.zones {
		var err error
		switch {
		case d.dryRun:
		case z.config.CrosEC:
			err = d.ec.Auto()
		default:
			err = d.set(ctx, z, z.Failsafe)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("zone %s: %w", z.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (d *daemon) run(ctx context.Context) error {
	interval := time.Duration(d.config.Interval * float64(time.Second))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	if err := notify.Send("READY=1"); err != nil {
		return err
	}
	last := time.Now().Add(-interval)
	for {
		now := time.Now()
		d.update(ctx, now.Sub(last))
		last = now
		if err := notify.Send("WATCHDOG=1"); err != nil {
			log.Printf("watchdog: %v", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func main() {
	log.SetFlags(0)
	path := flag.String("config", "/etc/pidfan.json", "config file")
	dryRun := flag.Bool("dry-run", false, "only log what would be set")
	trace := flag.Bool("trace", false, "log every update")
	check := flag.Bool("check", false, "check the config and exit")
	failsafe := flag.Bool("failsafe", false, "set the failsafe duties (or give the fans back to the EC) and exit")
	flag.Parse()

	c, err := loadConfig(*path)
	if err != nil {
		log.Fatal(err)
	}
	if *check {
		return
	}
	d := newDaemon(c)
	d.dryRun, d.trace = *dryRun, *trace
	if !*failsafe {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err = d.run(ctx)
		stop()
	}
	if err := errors.Join(err, d.failsafe()); err != nil {
		log.Fatal(err)
	}
}
