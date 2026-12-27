package control

import (
	"errors"
	"math"
	"testing"
	"time"
)

func fixed(values map[string]float64) Reader {
	return func(name string) (float64, error) {
		if v, ok := values[name]; ok {
			return v, nil
		}
		return 0, errors.New("no sensor " + name)
	}
}

func testZone() ZoneConfig {
	return ZoneConfig{
		Name: "test", Min: 30, Max: 100, Failsafe: 70,
		Loops: []LoopConfig{{Name: "a", Sensor: "a", Target: 50, Kp: 2, Ki: 0.1, Critical: 90}},
	}
}

func run(z *Zone, read Reader, seconds int) float64 {
	duty := 0.0
	for range seconds {
		duty, _ = z.Update(read, time.Second)
	}
	return duty
}

func TestMinBelowTargetAndNoWindup(t *testing.T) {
	z := NewZone(testZone())
	temps := map[string]float64{"a": 40}
	if duty := run(z, fixed(temps), 600); duty != 30 {
		t.Fatalf("duty %v below target, want min", duty)
	}
	// An hour against the upper end must not take an hour to come back from
	temps["a"] = 85
	if duty := run(z, fixed(temps), 3600); duty != 100 {
		t.Fatalf("duty %v, want max", duty)
	}
	temps["a"] = 45
	if duty := run(z, fixed(temps), 150); duty != 30 {
		t.Fatalf("duty %v long after the load, want min", duty)
	}
}

func TestCriticalIsImmediateWithHysteresis(t *testing.T) {
	c := testZone()
	c.Rise, c.Fall = 1, 1
	z := NewZone(c)
	temps := map[string]float64{"a": 40}
	run(z, fixed(temps), 10)
	temps["a"] = 91
	if duty := run(z, fixed(temps), 1); duty != 100 {
		t.Fatalf("duty %v at critical, want max at once", duty)
	}
	temps["a"] = 88
	if duty := run(z, fixed(temps), 1); duty != 100 {
		t.Fatalf("duty %v within the hysteresis, want max", duty)
	}
}

func TestLoopMax(t *testing.T) {
	c := testZone()
	c.Loops[0].Max = 60
	z := NewZone(c)
	temps := map[string]float64{"a": 85}
	if duty := run(z, fixed(temps), 600); duty != 60 {
		t.Fatalf("duty %v, want the loop's max", duty)
	}
	temps["a"] = 95
	if duty := run(z, fixed(temps), 1); duty != 100 {
		t.Fatalf("duty %v at critical, want the zone's max", duty)
	}
}

func TestLostSensor(t *testing.T) {
	z := NewZone(testZone())
	temps := map[string]float64{"a": 40}
	run(z, fixed(temps), 10)
	delete(temps, "a")
	if duty := run(z, fixed(temps), 3); duty != 30 {
		t.Fatalf("duty %v right after losing the sensor, want no change", duty)
	}
	if duty := run(z, fixed(temps), 3); duty != 70 {
		t.Fatalf("duty %v without a sensor, want failsafe", duty)
	}
	temps["a"] = 40
	if duty := run(z, fixed(temps), 60); duty != 30 {
		t.Fatalf("duty %v with the sensor back, want min", duty)
	}
}

func TestLostSensorAtStart(t *testing.T) {
	if duty := run(NewZone(testZone()), fixed(nil), 1); duty != 70 {
		t.Fatalf("duty %v, want failsafe", duty)
	}
}

func TestHighestLoopWins(t *testing.T) {
	c := testZone()
	c.Loops = append(c.Loops, LoopConfig{Name: "b", Sensor: "b", Target: 30, Kp: 10})
	z := NewZone(c)
	// b is 5 K over its target: 30 + 5*10
	if duty := run(z, fixed(map[string]float64{"a": 40, "b": 35}), 5); duty != 80 {
		t.Fatalf("duty %v, want 80", duty)
	}
}

func TestSlew(t *testing.T) {
	c := testZone()
	c.Rise, c.Fall = 5, 1
	z := NewZone(c)
	temps := map[string]float64{"a": 40}
	run(z, fixed(temps), 2)
	temps["a"] = 89
	if duty := run(z, fixed(temps), 4); duty != 50 {
		t.Fatalf("duty %v after rising for 4 s, want 50", duty)
	}
	temps["a"] = 40
	if duty := run(z, fixed(temps), 5); duty != 45 {
		t.Fatalf("duty %v after falling for 5 s, want 45", duty)
	}
}

func TestStopsAndStarts(t *testing.T) {
	c := testZone()
	c.Min, c.Start, c.StopAfter = 15, 20, 30
	c.Rise, c.Fall = 5, 1
	c.Loops[0].Ki = 0
	c.Loops[0].StopMargin = 8
	z := NewZone(c)
	temps := map[string]float64{"a": 45}
	if duty := run(z, fixed(temps), 5); duty != 0 {
		t.Fatalf("duty %v when cool, want off", duty)
	}
	temps["a"] = 59 // asks for 18
	if duty := run(z, fixed(temps), 5); duty != 0 {
		t.Fatalf("duty %v below start, want off", duty)
	}
	temps["a"] = 61 // asks for 22
	if duty := run(z, fixed(temps), 5); duty != 22 {
		t.Fatalf("duty %v above start, want 22", duty)
	}
	temps["a"] = 45 // below target, but not by the margin
	if duty := run(z, fixed(temps), 600); duty != 15 {
		t.Fatalf("duty %v within the stop margin, want min", duty)
	}
	temps["a"] = 40
	if duty := run(z, fixed(temps), 20); duty != 15 {
		t.Fatalf("duty %v before stopAfter, want min", duty)
	}
	if duty := run(z, fixed(temps), 20); duty != 0 {
		t.Fatalf("duty %v after stopAfter, want off", duty)
	}
}

func TestStallIsNotIntegrated(t *testing.T) {
	z := NewZone(testZone())
	read := fixed(map[string]float64{"a": 51})
	run(z, read, 1)
	duty, _ := z.Update(read, time.Hour)
	if math.Abs(duty-32) > 1 {
		t.Fatalf("duty %v after a stall, want about 32", duty)
	}
}

func TestValidate(t *testing.T) {
	good := testZone()
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, breakIt := range map[string]func(*ZoneConfig){
		"failsafe":   func(c *ZoneConfig) { c.Failsafe = 0 },
		"range":      func(c *ZoneConfig) { c.Min = 100 },
		"no loops":   func(c *ZoneConfig) { c.Loops = nil },
		"no gains":   func(c *ZoneConfig) { c.Loops = []LoopConfig{{Name: "a", Sensor: "a"}} },
		"critical":   func(c *ZoneConfig) { c.Loops = []LoopConfig{{Name: "a", Sensor: "a", Kp: 1, Target: 50, Critical: 40}} },
		"loop max":   func(c *ZoneConfig) { c.Loops[0].Max = 20 },
		"over start": func(c *ZoneConfig) { c.Start = 90 },
	} {
		c := testZone()
		breakIt(&c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
