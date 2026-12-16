// Package features runs optional parts of the daemon that the user switches
// on per device, such as shutdownd. Which ones are on is device state (the
// daemon's settings); every feature starts out off.
package features

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/FoxDenHome/core/vpn/internal/api"
)

// Feature is one optional part of the daemon.
type Feature interface {
	Name() string
	Description() string
	// Run serves the feature until ctx ends, calling ready once it is up.
	// An error makes the manager run it again after a while.
	Run(ctx context.Context, ready func(detail string)) error
}

// legacy is a feature that replaces a separately installed service.
type legacy interface {
	// migrateLegacy turns the old service off and removes it, reporting
	// whether it was on.
	migrateLegacy(ctx context.Context) (wasOn bool)
}

const retryInterval = 5 * time.Second

// Manager runs the enabled features.
type Manager struct {
	catalog []Feature
	retry   time.Duration
	wake    chan struct{}

	mu      sync.Mutex
	enabled map[string]bool
	status  map[string]api.Feature
}

// NewManager knows the features this build offers; stateDir is the daemon's.
func NewManager(stateDir string) *Manager {
	return newManager(catalog(stateDir, DefaultSystem()))
}

func newManager(catalog []Feature) *Manager {
	return &Manager{
		catalog: catalog,
		retry:   retryInterval,
		wake:    make(chan struct{}, 1),
		enabled: map[string]bool{},
		status:  map[string]api.Feature{},
	}
}

// Known reports whether this build offers the feature.
func (m *Manager) Known(name string) bool { return m.lookup(name) != nil }

func (m *Manager) lookup(name string) Feature {
	for _, f := range m.catalog {
		if f.Name() == name {
			return f
		}
	}
	return nil
}

// MigrateLegacy turns off and removes the services features replace, and
// returns the features whose old service was on.
func (m *Manager) MigrateLegacy(ctx context.Context) []string {
	var on []string
	for _, f := range m.catalog {
		if l, ok := f.(legacy); ok && l.migrateLegacy(ctx) {
			on = append(on, f.Name())
		}
	}
	return on
}

// SetEnabled updates which features are on; absent ones are off.
func (m *Manager) SetEnabled(enabled map[string]bool) {
	m.mu.Lock()
	m.enabled = map[string]bool{}
	for k, v := range enabled {
		m.enabled[k] = v
	}
	m.mu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

type instance struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// Run starts and stops features as they are switched until ctx ends, then
// stops them all.
func (m *Manager) Run(ctx context.Context) {
	running := map[string]*instance{}
	defer func() {
		for name, in := range running {
			in.cancel()
			<-in.done
			delete(running, name)
		}
	}()
	for {
		m.mu.Lock()
		enabled := m.enabled
		m.mu.Unlock()
		for _, f := range m.catalog {
			name := f.Name()
			in := running[name]
			switch {
			case enabled[name] && in == nil:
				fctx, cancel := context.WithCancel(ctx)
				in = &instance{cancel: cancel, done: make(chan struct{})}
				running[name] = in
				m.setStatus(f, api.FeatureStarting, "")
				go func() {
					defer close(in.done)
					m.serve(fctx, f)
				}()
			case !enabled[name] && in != nil:
				in.cancel()
				<-in.done
				delete(running, name)
				m.setStatus(f, api.FeatureOff, "")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		}
	}
}

// serve runs f until ctx ends, again after every failure.
func (m *Manager) serve(ctx context.Context, f Feature) {
	for {
		err := f.Run(ctx, func(detail string) { m.setStatus(f, api.FeatureRunning, detail) })
		if ctx.Err() != nil {
			return
		}
		detail := "stopped"
		if err != nil {
			detail = err.Error()
		}
		m.setStatus(f, api.FeatureError, detail)
		select {
		case <-ctx.Done():
			return
		case <-time.After(m.retry):
		}
	}
}

// Status lists every feature with its current state.
func (m *Manager) Status() []api.Feature {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]api.Feature, 0, len(m.catalog))
	for _, f := range m.catalog {
		st, ok := m.status[f.Name()]
		if !ok {
			st = api.Feature{Name: f.Name(), Description: f.Description(), State: api.FeatureOff}
		}
		st.Enabled = m.enabled[f.Name()]
		if st.Enabled && st.State == api.FeatureOff {
			st.State = api.FeatureStarting // Run has not got to it yet
		}
		out = append(out, st)
	}
	return out
}

func (m *Manager) setStatus(f Feature, state, detail string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.status[f.Name()]
	if prev.State != state || prev.Detail != detail {
		log.Printf("feature %s: %s %s", f.Name(), state, detail)
	}
	m.status[f.Name()] = api.Feature{Name: f.Name(), Description: f.Description(), State: state, Detail: detail}
}
