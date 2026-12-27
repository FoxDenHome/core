// Package control is the control loop: one PID per temperature, and zones of fans
// that follow the most demanding of their PIDs.
package control

import "math"

// LoopConfig is one PID: it asks for as much fan as holds a temperature at Target.
type LoopConfig struct {
	Name   string  `json:"name"`
	Sensor string  `json:"sensor"`
	Target float64 `json:"target"`
	// Gains, in % of duty per K, per K·s and per K/s
	Kp float64 `json:"kp"`
	Ki float64 `json:"ki"`
	Kd float64 `json:"kd"`
	// Filter is the time constant (s) of the low-pass in front of the PID, which hides
	// spikes that are over before a fan could do anything about them
	Filter float64 `json:"filter"`
	// Max is the most duty (%) the loop may ask for, for a temperature that more fan stops
	// helping at some point. 0: the zone's.
	Max float64 `json:"max"`
	// StopMargin is how far (K) below Target it has to be before the zone's fans may stop.
	// Without it they start and stop all the time at a load that needs less than Min.
	StopMargin float64 `json:"stopMargin"`
	// Critical is the (filtered) temperature at which the zone goes to its maximum at
	// once, until it's criticalHysteresis below. 0: none.
	Critical float64 `json:"critical"`
}

const criticalHysteresis = 3

// Loop is the state of one PID.
type Loop struct {
	LoopConfig
	primed   bool
	value    float64
	integral float64
	critical bool
}

// Value is the filtered temperature.
func (l *Loop) Value() float64 { return l.value }

// IsCritical says whether the loop is above its critical temperature.
func (l *Loop) IsCritical() bool { return l.critical }

// Reset forgets everything, for when there was no reading for a while.
func (l *Loop) Reset() { l.primed, l.critical, l.integral = false, false, 0 }

// Update takes a reading dt seconds after the last one and returns the duty the loop
// asks for, from lo to hi.
func (l *Loop) Update(reading, dt, lo, hi float64) float64 {
	if !l.primed {
		l.primed = true
		l.value = reading
		l.integral = lo
	}
	previous := l.value
	l.value += (reading - l.value) * dt / (l.Filter + dt)

	if l.updateCritical(l.value) {
		return hi
	}
	if l.Max > 0 {
		hi = math.Min(hi, l.Max)
	}

	// The derivative is of the measurement and already filtered
	rate := 0.0
	if dt > 0 {
		rate = (l.value - previous) / dt
	}
	err := l.value - l.Target
	fast := l.Kp*err + l.Kd*rate

	// Don't wind up while there's no more fan to give. Downwards it may always go: what it
	// held for the last load says nothing about the next.
	if err < 0 || fast+l.integral < hi {
		l.integral += l.Ki * err * dt
	}
	l.integral = clamp(l.integral, lo, hi)
	return clamp(fast+l.integral, lo, hi)
}

// updateCritical updates the critical state for a temperature.
func (l *Loop) updateCritical(value float64) bool {
	switch {
	case l.Critical <= 0:
		l.critical = false
	case value >= l.Critical:
		l.critical = true
	case value < l.Critical-criticalHysteresis:
		l.critical = false
	}
	return l.critical
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }
