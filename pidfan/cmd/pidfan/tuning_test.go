package main

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/FoxDenHome/core/pidfan/internal/control"
)

// These run the hosts' real configs against a thermal model of each host. The models have
// two parts in series, a die that follows its power within seconds and a heatsink or water
// loop that takes minutes, and were fitted to recordings of the machines (README.md, "Tuning").
type plant struct {
	capacity float64                    // of the slow part, J/K
	ambient  float64                    // °C
	conduct  func(duty float64) float64 // from the slow part to the air, W/K
	junction float64                    // from the die to the slow part, K/W
	lag      float64                    // of the die, s
	throttle float64                    // °C at which the CPU holds itself by using less

	slow, die, watts float64
}

func (p *plant) step(watts, duty float64) {
	p.watts = watts
	if limit := (p.throttle - p.slow) / p.junction; watts > limit {
		p.watts = limit
	}
	p.slow += (p.watts - p.conduct(duty)*(p.slow-p.ambient)) / p.capacity
	p.die += (p.slow + p.junction*p.watts - p.die) * (1 - math.Exp(-1/p.lag))
}

// The recording of fennec doesn't settle how much of the water loop's cooling comes from the
// fans: these two fit it about equally well, so the loops have to work with both.
var fennecPlants = map[string]func() *plant{
	"weak fans": func() *plant {
		return &plant{
			capacity: 5800, junction: 0.27,
			conduct: func(duty float64) float64 { return 3.8 + 1.7*0.0245*duty },
		}
	},
	"strong fans": func() *plant {
		return &plant{
			capacity: 10000, junction: 0.28,
			conduct: func(duty float64) float64 { return 0.23 + 4.06*0.0245*duty },
		}
	},
}

func fennecPlant(fit string, warmer float64) *plant {
	p := fennecPlants[fit]()
	p.ambient = 15 + warmer // as fitted, below the real one
	p.lag, p.throttle = 3, 95
	p.slow, p.die = p.ambient+15, p.ambient+20
	return p
}

// airflow is how much of the measured airflow a duty gives: how duty maps to speed on this
// laptop wasn't measured, only what speeds do.
func capefoxPlant(warmer, airflow float64) *plant {
	ambient := 35.2 + warmer // inside the laptop
	return &plant{
		capacity: 36, ambient: ambient, junction: 1.11, lag: 1.6, throttle: 100,
		conduct: func(duty float64) float64 { return 0.51 + 0.33*math.Pow(airflow*0.046*duty, 1.2) },
		slow:    ambient + 7, die: ambient + 13,
	}
}

type result struct {
	low, high, mean float64 // of the duty
	changes         int     // of the duty
	slow, die       float64 // highest temperatures
	last            float64 // duty at the end
}

// simulate runs a zone for the given seconds and reports on what comes after settle.
func simulate(t *testing.T, host, zone string, p *plant, slowSensor string, watts func(second int) float64, settle, seconds int) result {
	t.Helper()
	c, err := loadConfig("../../configs/" + host + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var z *control.Zone
	for _, candidate := range c.Zones {
		if candidate.Name == zone {
			z = control.NewZone(candidate.ZoneConfig)
		}
	}
	if z == nil {
		t.Fatalf("no zone %s", zone)
	}
	read := func(sensor string) (float64, error) {
		switch sensor {
		case "hwmon:k10temp/Tctl":
			return p.die, nil
		case slowSensor:
			return math.Round(p.slow*10) / 10, nil
		}
		return 30, nil // everything else is cool
	}
	r := result{low: 100}
	duty, previous := 0.0, 0.0
	for second := range seconds {
		p.step(watts(second), duty)
		duty, _ = z.Update(read, time.Second)
		if second >= settle {
			r.low, r.high = math.Min(r.low, duty), math.Max(r.high, duty)
			r.mean += duty / float64(seconds-settle)
			r.slow, r.die = math.Max(r.slow, p.slow), math.Max(r.die, p.die)
			if duty != previous {
				r.changes++
			}
		}
		previous = duty
	}
	r.last = duty
	return r
}

func constant(watts float64) func(int) float64 { return func(int) float64 { return watts } }

func spikes(low, high float64, on, period int) func(int) float64 {
	return func(second int) float64 {
		if second%period < on {
			return high
		}
		return low
	}
}

const coolant = "openlinkhub:15"

func TestFennecRadiatorHoldsCoolant(t *testing.T) {
	for fit := range fennecPlants {
		for _, warmer := range []float64{0, 4, 8} {
			for _, watts := range []float64{120, 160, 200} {
				t.Run(fmt.Sprintf("%s +%.0f°C %.0f W", fit, warmer, watts), func(t *testing.T) {
					r := simulate(t, "fennec", "radiator", fennecPlant(fit, warmer), coolant, constant(watts), 5400, 7200)
					t.Logf("%+v", r)
					if r.slow > 46 && r.low < 100 {
						t.Errorf("coolant at %.1f°C with fans to spare", r.slow)
					}
					if r.high-r.low > 4 {
						t.Errorf("duty swings from %.0f to %.0f", r.low, r.high)
					}
				})
			}
		}
	}
}

func TestFennecSpikesAreQuiet(t *testing.T) {
	for fit := range fennecPlants {
		for _, zone := range []string{"radiator", "pump"} {
			for _, period := range []int{15, 40} {
				t.Run(fmt.Sprintf("%s %s every %d s", fit, zone, period), func(t *testing.T) {
					r := simulate(t, "fennec", zone, fennecPlant(fit, 4), coolant, spikes(100, 220, period/3, period), 5400, 7200)
					t.Logf("%+v", r)
					if r.high-r.low > 6 {
						t.Errorf("duty swings from %.0f to %.0f", r.low, r.high)
					}
				})
			}
		}
	}
}

func TestCapefoxIgnoresShortSpikes(t *testing.T) {
	// What makes the EC run its fans at 2300 rpm for good: 4 s of full load every 15 s
	r := simulate(t, "capefox", "fans", capefoxPlant(0, 1), "", spikes(4.5, 47, 4, 15), 300, 1800)
	t.Logf("%+v", r)
	if r.high > 35 || r.high-r.low > 6 {
		t.Errorf("duty from %.0f to %.0f", r.low, r.high)
	}
}

func TestCapefoxLoads(t *testing.T) {
	for _, airflow := range []float64{0.6, 1, 1.5} {
		for _, warmer := range []float64{0, 8} {
			for _, watts := range []float64{15, 20, 25, 30, 45} {
				t.Run(fmt.Sprintf("%.0f W +%.0f°C airflow %.1f", watts, warmer, airflow), func(t *testing.T) {
					p := capefoxPlant(warmer, airflow)
					r := simulate(t, "capefox", "fans", p, "", constant(watts), 900, 2700)
					t.Logf("%+v at %.0f W", r, p.watts)
					if r.high > 70 || r.high-r.low > 4 {
						t.Errorf("duty from %.0f to %.0f", r.low, r.high)
					}
					if r.die > 87 && r.low < 68 {
						t.Errorf("%.1f°C with fans to spare", r.die)
					}
				})
			}
		}
	}
}

func TestCapefoxGoesQuietAgain(t *testing.T) {
	r := simulate(t, "capefox", "fans", capefoxPlant(0, 1), "", func(second int) float64 {
		if second < 600 {
			return 45
		}
		return 5
	}, 720, 900)
	t.Logf("%+v", r)
	if r.high > 0 {
		t.Errorf("still at %.0f%% two minutes after the load", r.high)
	}
}
