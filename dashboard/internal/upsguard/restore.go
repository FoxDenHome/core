package upsguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"sync"
	"time"
)

// What Restorer remembers of a console, until it has been back up for a while.
const (
	// stateOff: Guard shut it down.
	stateOff = "off"
	// stateCycled: and its outlet was cycled since, which is only done once.
	stateCycled = "cycled"
)

// Power is what Restorer needs of Controller.
type Power interface {
	Outlet(ctx context.Context, o *Outlet) (OutletState, error)
	Cycle(ctx context.Context, o *Outlet) error
}

// Restorer turns consoles that Guard shut down back on, by cycling their
// outlet: a console that powered off only starts when its power comes back,
// which it never loses if mains returns before the UPS is empty.
//
// It only ever touches a console Guard shut down, and only once, after line
// power was back and the console off for After without a break.
type Restorer struct {
	Consoles []*Console
	Power    Power
	// Answers says whether the console is up (Answers, but for tests).
	Answers func(context.Context, *Console) bool
	// Path is the file that remembers across restarts, as the router this runs
	// on may go down as well.
	Path string
	// After is how long line power and the console's state must have lasted.
	After time.Duration
	// MinCharge is the battery charge to wait for, in percent.
	MinCharge int

	mu     sync.Mutex
	states map[string]string
	ready  map[string]bool

	// Only Step uses these. Since when each console is up or down.
	up     map[string]bool
	since  map[string]time.Time
	logged map[string]string
}

// Answers says whether the console accepts connections.
func Answers(ctx context.Context, con *Console) bool {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", con.Address)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// Load reads what was remembered.
func (r *Restorer) Load() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states = map[string]string{}
	b, err := os.ReadFile(r.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &r.states); err != nil {
		r.states = map[string]string{}
		return fmt.Errorf("%s: %w", r.Path, err)
	}
	if r.states == nil {
		r.states = map[string]string{}
	}
	return nil
}

func (r *Restorer) state(con *Console) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.states[con.Name]
}

// set remembers a console's state ("" to forget it), on disk too.
func (r *Restorer) set(con *Console, state string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.states == nil {
		r.states = map[string]string{}
	}
	if state == "" {
		delete(r.states, con.Name)
	} else {
		r.states[con.Name] = state
	}
	b, err := json.Marshal(r.states)
	if err != nil {
		return err
	}
	tmp := r.Path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	// Power may be about to go
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp, r.Path)
}

// Down notes that Guard shut the console down.
func (r *Restorer) Down(con *Console) {
	if con.Outlet == nil {
		return
	}
	if err := r.set(con, stateOff); err != nil {
		log.Printf("can't remember that %s was shut down: %v", con.Name, err)
	}
}

// note logs msg unless it was the last one about the console.
func (r *Restorer) note(con *Console, msg string) {
	if r.logged[con.Name] != msg {
		r.logged[con.Name] = msg
		log.Printf("%s: %s", con.Name, msg)
	}
}

// Step checks on the consoles that were shut down. lineSince is since when
// the UPS is known to be on line power without a break, zero if it isn't.
func (r *Restorer) Step(ctx context.Context, now, lineSince time.Time, ups Reading) {
	if r.up == nil {
		r.up, r.since, r.logged = map[string]bool{}, map[string]time.Time{}, map[string]string{}
	}
	for _, con := range r.Consoles {
		state := r.state(con)
		if con.Outlet == nil || state == "" || lineSince.IsZero() {
			delete(r.since, con.Name)
			delete(r.logged, con.Name)
			continue
		}
		// It may still be shutting down, or starting up by itself: only what
		// lasted counts
		up := r.Answers(ctx, con)
		if _, ok := r.since[con.Name]; !ok || r.up[con.Name] != up {
			r.up[con.Name], r.since[con.Name] = up, now
		}
		if now.Sub(r.since[con.Name]) < r.After || now.Sub(lineSince) < r.After {
			continue
		}
		switch {
		case up:
			if err := r.set(con, ""); err != nil {
				r.note(con, fmt.Sprintf("back up, but can't note that: %v", err))
				continue
			}
			log.Printf("%s is back up", con.Name)
		case state == stateCycled:
			r.note(con, "still off after its outlet was cycled, turn it on by hand")
		case !ups.HasCharge || ups.Charge < r.MinCharge:
			r.note(con, fmt.Sprintf("off, waiting for the battery to reach %d%%", r.MinCharge))
		default:
			r.cycle(ctx, con)
		}
	}
}

func (r *Restorer) cycle(ctx context.Context, con *Console) {
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := r.Power.Outlet(cctx, con.Outlet)
	switch {
	case err != nil:
		r.note(con, fmt.Sprintf("off, but can't read its outlet: %v", err))
		return
	case !out.On:
		r.note(con, "off, but its outlet was turned off, leaving it alone")
		return
	case out.Watts > con.Outlet.OffWatts:
		// Running, with only the network to it broken
		r.note(con, "doesn't answer, but draws too much power to be off, leaving it alone")
		return
	}
	// First, so that nothing can make it happen twice
	if err := r.set(con, stateCycled); err != nil {
		r.note(con, fmt.Sprintf("off, but can't note that its outlet gets cycled: %v", err))
		return
	}
	log.Printf("turning %s back on: cycling outlet %d (%s, %.1f W)", con.Name, con.Outlet.Index, out.Name, out.Watts)
	if err := r.Power.Cycle(cctx, con.Outlet); err != nil {
		log.Printf("cycling the outlet of %s failed, turn it on by hand: %v", con.Name, err)
	}
	// It gets the full time to start
	delete(r.since, con.Name)
}

// CheckOutlets checks that the outlets could be cycled.
func (r *Restorer) CheckOutlets(ctx context.Context) {
	for _, con := range r.Consoles {
		if con.Outlet == nil {
			continue
		}
		octx, cancel := context.WithTimeout(ctx, time.Minute)
		_, err := r.Power.Outlet(octx, con.Outlet)
		cancel()
		r.mu.Lock()
		was, known := r.ready[con.Name]
		if r.ready == nil {
			r.ready = map[string]bool{}
		}
		r.ready[con.Name] = err == nil
		r.mu.Unlock()
		switch {
		case err != nil && (was || !known):
			log.Printf("%s can't be turned back on after an outage: %v", con.Name, err)
		case err == nil && !was:
			log.Printf("%s can be turned back on after an outage", con.Name)
		}
	}
}

// WriteMetrics writes the state in Prometheus' text format.
func (r *Restorer) WriteMetrics(w io.Writer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	num := map[bool]int{true: 1}
	if _, err := fmt.Fprint(w, "# TYPE upsguard_restore_ready gauge\n# TYPE upsguard_console_off gauge\n"); err != nil {
		return err
	}
	for _, con := range r.Consoles {
		if con.Outlet == nil {
			continue
		}
		if ready, ok := r.ready[con.Name]; ok {
			if _, err := fmt.Fprintf(w, "upsguard_restore_ready{console=%q} %d\n", con.Name, num[ready]); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, "upsguard_console_off{console=%q} %d\n", con.Name, num[r.states[con.Name] != ""]); err != nil {
			return err
		}
	}
	return nil
}
