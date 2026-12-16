package features

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FoxDenHome/core/vpn/internal/api"
)

type fakeFeature struct {
	runs    atomic.Int32
	running atomic.Bool
	fail    atomic.Bool
}

func (*fakeFeature) Name() string        { return "fake" }
func (*fakeFeature) Description() string { return "test" }

func (f *fakeFeature) Run(ctx context.Context, ready func(string)) error {
	f.runs.Add(1)
	if f.fail.Load() {
		return errors.New("broken")
	}
	f.running.Store(true)
	defer f.running.Store(false)
	ready("up")
	<-ctx.Done()
	return nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestManagerSwitchesFeatures(t *testing.T) {
	f := &fakeFeature{}
	m := newManager([]Feature{f})
	m.retry = 10 * time.Millisecond
	if st := m.Status()[0]; st.State != api.FeatureOff || st.Enabled {
		t.Fatalf("fresh: %+v", st)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()

	m.SetEnabled(map[string]bool{"fake": true})
	waitFor(t, "running", func() bool { st := m.Status()[0]; return st.State == api.FeatureRunning && st.Enabled })

	m.SetEnabled(map[string]bool{"fake": false})
	waitFor(t, "off", func() bool { return m.Status()[0].State == api.FeatureOff && !f.running.Load() })

	// A failing feature is retried and reports why.
	f.fail.Store(true)
	m.SetEnabled(map[string]bool{"fake": true})
	waitFor(t, "retries", func() bool { return f.runs.Load() >= 4 })
	if st := m.Status()[0]; st.State != api.FeatureError || st.Detail != "broken" {
		t.Fatalf("failing: %+v", st)
	}
	f.fail.Store(false)
	waitFor(t, "recovered", func() bool { return m.Status()[0].State == api.FeatureRunning })

	cancel()
	<-done
	if f.running.Load() {
		t.Fatal("feature still running after the manager stopped")
	}
}
