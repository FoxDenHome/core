package control

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// ZoneConfig is a group of fans (or a pump) that run at one duty.
type ZoneConfig struct {
	Name string `json:"name"`
	// Min and Max are the duties (%) between which the fans run
	Min float64 `json:"min"`
	Max float64 `json:"max"`
	// Start turns the fans off while less than this duty is asked for, and StopAfter is
	// for how long (s) nothing at all has to be asked for, with every loop below its
	// StopMargin, before they stop again.
	// Start 0: they always run.
	Start     float64 `json:"start"`
	StopAfter float64 `json:"stopAfter"`
	// Rise and Fall are how fast the duty may change (%/s). 0: at once.
	Rise float64 `json:"rise"`
	Fall float64 `json:"fall"`
	// Deadband is the smallest change of duty worth hearing (%)
	Deadband float64 `json:"deadband"`
	// Failsafe is the duty when a sensor can't be read, and what's left behind on exit
	Failsafe float64      `json:"failsafe"`
	Loops    []LoopConfig `json:"loops"`
}

// Validate checks what would make the loop unsafe or do nothing.
func (c *ZoneConfig) Validate() error {
	if c.Name == "" {
		return fmt.Errorf("a zone has no name")
	}
	fail := func(format string, args ...any) error {
		return fmt.Errorf("zone %s: %s", c.Name, fmt.Sprintf(format, args...))
	}
	if c.Min < 0 || c.Max > 100 || c.Min >= c.Max {
		return fail("min and max must be 0 <= min < max <= 100")
	}
	if c.Failsafe < math.Max(c.Min, c.Start) || c.Failsafe > c.Max || c.Failsafe == 0 {
		return fail("failsafe must be from min (and start) to max, and not 0")
	}
	if c.Start < 0 || c.Start > c.Max || c.StopAfter < 0 || c.Rise < 0 || c.Fall < 0 || c.Deadband < 0 {
		return fail("start, stopAfter, rise, fall and deadband can't be negative, nor start above max")
	}
	if len(c.Loops) == 0 {
		return fail("no loops")
	}
	for _, l := range c.Loops {
		if l.Name == "" || l.Sensor == "" {
			return fail("a loop needs a name and a sensor")
		}
		if l.Kp < 0 || l.Ki < 0 || l.Kd < 0 || l.Filter < 0 || l.StopMargin < 0 || l.Kp+l.Ki == 0 {
			return fail("loop %s: gains, filter and stopMargin can't be negative, and kp or ki must be set", l.Name)
		}
		if l.Max != 0 && (l.Max <= math.Max(c.Min, c.Start) || l.Max > c.Max) {
			return fail("loop %s: max must be above the zone's min and start, and not above its max", l.Name)
		}
		if l.Critical != 0 && l.Critical <= l.Target {
			return fail("loop %s: critical must be above target", l.Name)
		}
	}
	return nil
}

// sensorGrace is how long a sensor may fail before its loop asks for the failsafe duty.
const sensorGrace = 5 * time.Second

// maxStep bounds the time one update stands for, so a stall isn't integrated in one go.
const maxStep = 5.0

type loopState struct {
	Loop
	demand  float64
	missing time.Duration
	failed  bool
}

// Zone is the state of a zone.
type Zone struct {
	ZoneConfig
	loops   []*loopState
	duty    float64 // after the slew limit
	sent    float64 // after the deadband
	primed  bool
	running bool
	idle    float64 // for how long nothing has been asked for (s)
}

// NewZone makes a zone from a valid config.
func NewZone(c ZoneConfig) *Zone {
	z := &Zone{ZoneConfig: c}
	for _, l := range c.Loops {
		z.loops = append(z.loops, &loopState{Loop: Loop{LoopConfig: l}, demand: c.Failsafe})
	}
	return z
}

// Reader reads a sensor.
type Reader func(sensor string) (float64, error)

// Update reads the zone's sensors, dt after the last time, and returns the duty (%).
// The errors are those of sensors that started or stopped failing, for the log.
func (z *Zone) Update(read Reader, elapsed time.Duration) (float64, []error) {
	dt := math.Min(elapsed.Seconds(), maxStep)
	lo := z.Min
	if z.Start > 0 {
		lo = 0
	}

	var errs []error
	demand := lo
	critical, cool := false, true
	for _, l := range z.loops {
		value, err := read(l.Sensor)
		if err != nil {
			l.missing += elapsed
			if l.missing >= sensorGrace && !l.failed {
				l.failed = true
				l.Reset()
				l.demand = z.Failsafe
				errs = append(errs, fmt.Errorf("zone %s: loop %s has no reading, going to at least %.0f%%: %w", z.Name, l.Name, z.Failsafe, err))
			}
		} else {
			if l.failed {
				errs = append(errs, fmt.Errorf("zone %s: loop %s reads again", z.Name, l.Name))
			}
			l.failed, l.missing = false, 0
			wasCritical := l.IsCritical()
			l.demand = l.Update(value, dt, lo, z.Max)
			if l.IsCritical() && !wasCritical {
				errs = append(errs, fmt.Errorf("zone %s: loop %s is critical at %.1f°C", z.Name, l.Name, l.Value()))
			}
		}
		critical = critical || l.IsCritical()
		cool = cool && !l.failed && l.Value() < l.Target-l.StopMargin
		demand = math.Max(demand, l.demand)
	}

	demand = z.gate(demand, cool, dt)

	switch {
	case !z.primed || critical:
		z.duty = demand
	case demand > z.duty && z.Rise > 0:
		z.duty = math.Min(demand, math.Max(z.duty, z.Min)+z.Rise*dt)
	case demand < z.duty && z.Fall > 0:
		z.duty = math.Max(demand, z.duty-z.Fall*dt)
		if z.duty < z.Min {
			z.duty = demand
		}
	default:
		z.duty = demand
	}

	// The ends are always reached, or the fans would hang just short of off, min or max
	rounded := math.Round(z.duty)
	end := z.duty == demand && (demand == 0 || demand == z.Min || demand == z.Max)
	if !z.primed || end || math.Abs(rounded-z.sent) >= math.Max(z.Deadband, 1) {
		z.sent = rounded
	}
	z.primed = true
	return z.sent, errs
}

// gate turns the fans off and on, for zones that may stop.
func (z *Zone) gate(demand float64, cool bool, dt float64) float64 {
	if z.Start <= 0 {
		return demand
	}
	if demand > 0 || !cool {
		z.idle = 0
	} else {
		z.idle += dt
	}
	switch {
	case !z.running && demand >= z.Start:
		z.running = true
	case z.running && z.idle > 0 && z.idle >= z.StopAfter:
		z.running = false
	}
	if !z.running {
		return 0
	}
	return math.Max(demand, z.Min)
}

// String describes the state, for the log.
func (z *Zone) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %.0f%% (", z.Name, z.sent)
	for i, l := range z.loops {
		if i > 0 {
			b.WriteString(", ")
		}
		if l.failed {
			fmt.Fprintf(&b, "%s: no reading", l.Name)
		} else {
			fmt.Fprintf(&b, "%s %.1f/%.0f°C: %.0f%%", l.Name, l.Value(), l.Target, l.demand)
		}
	}
	b.WriteString(")")
	return b.String()
}
