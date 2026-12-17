package gui

import (
	"errors"
	"log"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/plscam360/internal/link2"
)

// Polling intervals.
const (
	// pollVisible: while the popup is open, everything is read this often.
	pollVisible = 700 * time.Millisecond
	// pollHidden: otherwise only the quick state (streaming, mode,
	// privacy), to notice an app opening the camera.
	pollHidden = 1500 * time.Millisecond
	// fullEvery: a full read happens at least this often, for the tooltip
	// and menu.
	fullEvery = 15 * time.Second
	// reconnectEvery: how often to look for an unplugged camera.
	reconnectEvery = 2 * time.Second
	// streamWarmup: how long a stream runs before plscam360 writes the
	// remembered mode (the camera ignores mode writes until it streams).
	streamWarmup = 1500 * time.Millisecond
)

// snapshot is what the controller reports to the UI after each poll.
type snapshot struct {
	// cam is nil while no camera is connected.
	cam *link2.Camera
	// full is set when state holds a full read; otherwise only quick is
	// fresh.
	full  bool
	state link2.State
	quick link2.Quick
	// desired is the remembered mode.
	desired link2.Mode
	// privacy is what to show for privacy: the camera's own value while it
	// streams; while idle (when it does not read back) the last one set.
	privacy bool
	err     error
}

// op is a queued camera write. Ops with the same key replace each other
// while queued, so a dragged slider only sends its latest value.
type op struct {
	key string
	fn  func(*link2.Camera) error
}

// modeTracker decides when to write the remembered mode. It is a pure state
// machine over polled observations, so it can be tested without a camera.
type modeTracker struct {
	desired     link2.Mode
	streaming   bool
	streamStart time.Time
	// applied is set once the mode was written for the current stream.
	applied bool
	written time.Time
}

// modeAction is what observe asks for.
type modeAction int

const (
	modeNothing modeAction = iota
	// modeWrite: write desired to the camera.
	modeWrite
	// modeAdopt: the camera changed mode by itself (palm gesture, the
	// touch circle on the camera); remember its mode as desired.
	modeAdopt
)

// observe takes a poll's quick state and returns what to do.
func (t *modeTracker) observe(q link2.Quick, now time.Time) modeAction {
	if !q.Streaming {
		t.streaming, t.applied = false, false
		return modeNothing
	}
	if !t.streaming {
		t.streaming, t.streamStart = true, now
	}
	if q.Mode == link2.ModeChanging || now.Sub(t.streamStart) < streamWarmup {
		return modeNothing
	}
	if !t.applied {
		t.applied = true
		if q.Mode != t.desired {
			t.written = now
			return modeWrite
		}
		return modeNothing
	}
	if now.Sub(t.written) < link2.ModeSettle {
		return modeNothing
	}
	if q.Mode != t.desired && q.Mode != link2.ModeChanging {
		t.desired = q.Mode
		return modeAdopt
	}
	return modeNothing
}

// set is a mode chosen in the UI. It returns true if it should be written
// now (the camera streams); otherwise it is written when a stream starts.
func (t *modeTracker) set(m link2.Mode, now time.Time) bool {
	t.desired = m
	if t.streaming && now.Sub(t.streamStart) >= streamWarmup {
		t.applied, t.written = true, now
		return true
	}
	return false
}

// controller owns the camera on its own goroutine.
type controller struct {
	report     func(snapshot)
	configPath string

	mu       sync.Mutex
	cfg      config
	queue    []op
	visible  bool
	privacy  bool
	tracker  modeTracker
	wake     chan struct{}
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

func newController(cfg config, configPath string, report func(snapshot)) *controller {
	return &controller{
		report:     report,
		configPath: configPath,
		cfg:        cfg,
		tracker:    modeTracker{desired: cfg.Mode},
		wake:       make(chan struct{}, 1),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
	}
}

func (c *controller) poke() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// do queues a write, replacing a queued one with the same key.
func (c *controller) do(key string, fn func(*link2.Camera) error) {
	c.mu.Lock()
	replaced := false
	for i := range c.queue {
		if c.queue[i].key == key {
			c.queue[i].fn = fn
			replaced = true
		}
	}
	if !replaced {
		c.queue = append(c.queue, op{key: key, fn: fn})
	}
	c.mu.Unlock()
	c.poke()
}

// setVisible switches between the popup's fast full polling and the
// hidden quick polling.
func (c *controller) setVisible(v bool) {
	c.mu.Lock()
	c.visible = v
	c.mu.Unlock()
	if v {
		c.poke()
	}
}

// setMode remembers m and writes it if the camera streams.
func (c *controller) setMode(m link2.Mode) {
	c.mu.Lock()
	now := c.tracker.set(m, time.Now())
	c.cfg.Mode = m
	cfg := c.cfg
	c.mu.Unlock()
	c.saveConfig(cfg)
	if now {
		c.do("mode", func(cam *link2.Camera) error { return cam.SetMode(m) })
	} else {
		c.poke()
	}
}

// setPrivacy switches privacy mode.
func (c *controller) setPrivacy(on bool) {
	c.mu.Lock()
	c.privacy = on
	c.mu.Unlock()
	c.do("privacy", func(cam *link2.Camera) error { return cam.SetPrivacy(on) })
}

// config returns a copy of the current config.
func (c *controller) config() config {
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg := c.cfg
	cfg.Presets = append([]Preset(nil), c.cfg.Presets...)
	return cfg
}

// setPresets replaces the saved presets.
func (c *controller) setPresets(p []Preset) {
	c.mu.Lock()
	c.cfg.Presets = p
	cfg := c.cfg
	c.mu.Unlock()
	c.saveConfig(cfg)
}

// setSection remembers whether a popup section is open.
func (c *controller) setSection(title string, open bool) {
	c.mu.Lock()
	sections := map[string]bool{title: open}
	for k, v := range c.cfg.Sections {
		if k != title {
			sections[k] = v
		}
	}
	c.cfg.Sections = sections
	cfg := c.cfg
	c.mu.Unlock()
	c.saveConfig(cfg)
}

func (c *controller) saveConfig(cfg config) {
	if c.configPath == "" {
		return
	}
	if err := cfg.save(c.configPath); err != nil {
		log.Printf("saving %s: %v", c.configPath, err)
	}
}

// close stops the goroutine and waits for it.
func (c *controller) close() {
	c.stopOnce.Do(func() { close(c.stop) })
	<-c.done
}

// gone reports whether err means the camera went away.
func gone(cam *link2.Camera, err error) bool {
	if errors.Is(err, syscall.ENODEV) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENXIO) {
		return true
	}
	if _, statErr := os.Stat(cam.USBPath); statErr != nil {
		return true
	}
	return false
}

func (c *controller) run() {
	defer close(c.done)
	var cam *link2.Camera
	defer func() {
		if cam != nil {
			_ = cam.Close()
		}
	}()
	var lastFull time.Time
	for {
		var wait time.Duration
		if cam == nil {
			var err error
			cam, err = link2.OpenFirst()
			if err != nil {
				cam = nil
				if !errors.Is(err, link2.ErrNotFound) {
					log.Printf("opening camera: %v", err)
				}
				c.report(snapshot{err: err})
				wait = reconnectEvery
			} else {
				lastFull = time.Time{}
			}
		}
		if cam != nil {
			if !c.step(cam, &lastFull) {
				_ = cam.Close()
				cam = nil
				c.report(snapshot{err: link2.ErrNotFound})
				continue
			}
			c.mu.Lock()
			wait = pollHidden
			if c.visible {
				wait = pollVisible
			}
			if len(c.queue) > 0 {
				wait = 0
			}
			c.mu.Unlock()
		}
		select {
		case <-c.stop:
			return
		case <-c.wake:
		case <-time.After(wait):
		}
	}
}

// step runs queued writes and one poll. It returns false if the camera is
// gone.
func (c *controller) step(cam *link2.Camera, lastFull *time.Time) bool {
	c.mu.Lock()
	queue := c.queue
	c.queue = nil
	visible := c.visible
	c.mu.Unlock()

	var opErr error
	for _, o := range queue {
		if err := o.fn(cam); err != nil {
			if gone(cam, err) {
				return false
			}
			log.Printf("%s: %v", o.key, err)
			opErr = err
		}
	}

	snap := snapshot{cam: cam, err: opErr}
	now := time.Now()
	if visible || len(queue) > 0 || now.Sub(*lastFull) >= fullEvery {
		s, err := cam.Read()
		if err != nil && gone(cam, err) {
			return false
		}
		snap.full, snap.state, snap.quick = true, s, s.Quick()
		*lastFull = now
	} else {
		q, err := cam.ReadQuick()
		if err != nil {
			if gone(cam, err) {
				return false
			}
			log.Printf("reading camera: %v", err)
		}
		snap.quick = q
	}

	c.mu.Lock()
	action := c.tracker.observe(snap.quick, now)
	desired := c.tracker.desired
	if snap.quick.Streaming {
		c.privacy = snap.quick.Privacy
	}
	snap.privacy = c.privacy
	snap.desired = desired
	if action == modeAdopt {
		c.cfg.Mode = desired
	}
	cfg := c.cfg
	c.mu.Unlock()

	switch action {
	case modeWrite:
		if err := cam.SetMode(desired); err != nil {
			if gone(cam, err) {
				return false
			}
			log.Printf("mode: %v", err)
		}
	case modeAdopt:
		c.saveConfig(cfg)
	}
	c.report(snap)
	return true
}
