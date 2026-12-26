package logins

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

func TestKeepAwake(t *testing.T) {
	e := newEnv(t)
	until := func(at time.Time) {
		b, err := json.Marshal(report.Orders{Hash: "h", AwakeUntil: at, Claims: []report.Order{}})
		if err == nil {
			err = os.WriteFile(e.cfg.Orders, b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		e.readOrders()
	}
	check := func(what string, locks int, fails bool) {
		t.Helper()
		if err := e.keepAwake(); (err != nil) != fails || e.sys.locks != locks {
			t.Errorf("%s: %d locks, %v", what, e.sys.locks, err)
		}
	}
	check("no orders", 0, false)
	until(e.at.Add(time.Hour)) // only announced
	check("work", 1, false)
	check("still", 1, false)
	e.sys.battery = true
	check("unplugged", 0, false)
	e.sys.battery = false
	check("plugged in", 1, false)

	e.sys.locks--
	e.sys.lost <- errors.New("killed")
	check("lost", 0, true)
	check("taken again", 1, false)

	e.at = e.at.Add(time.Hour) // the hub isn't needed for the end
	check("over", 0, false)
	e.sys.failing = true
	until(e.at.Add(time.Hour))
	check("failing", 0, true)
	e.sys.failing = false
	check("works again", 1, false)
	until(time.Time{})
	check("released", 0, false)

	until(e.at.Add(1000 * time.Hour))
	if e.awakeUntil.After(e.at.Add(longest)) {
		t.Errorf("awake until %s", e.awakeUntil)
	}
}
