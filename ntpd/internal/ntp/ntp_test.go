package ntp

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestTimestampRoundTrip(t *testing.T) {
	for _, tm := range []time.Time{
		time.Date(2026, 12, 9, 20, 0, 0, 123456789, time.UTC),
		// Era 1, after the seconds wrap
		time.Date(2040, 1, 1, 0, 0, 0, 500000000, time.UTC),
	} {
		got := ToTimestamp(tm).Time(tm)
		if d := got.Sub(tm).Abs(); d > time.Nanosecond {
			t.Errorf("%v came back as %v", tm, got)
		}
	}
}

func TestShort(t *testing.T) {
	if got := ToShort(1500 * time.Millisecond).Duration(); (got - 1500*time.Millisecond).Abs() > 20*time.Microsecond {
		t.Errorf("1.5s came back as %v", got)
	}
}

func request(version, mode uint8, transmit Timestamp) []byte {
	return Packet{Version: version, Mode: mode, Poll: 6, Transmit: transmit}.Marshal()
}

func TestRespond(t *testing.T) {
	now := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now.Add(time.Millisecond) }
	st := Status{
		Synced:    true,
		Stratum:   2,
		RefID:     [4]byte{10, 2, 1, 123},
		RefTime:   now.Add(-100 * time.Second),
		RootDelay: time.Millisecond,
		RootDisp:  time.Millisecond,
	}

	b, ok := Respond(request(4, ModeClient, 42), now, st, clock)
	if !ok {
		t.Fatal("no answer to a client request")
	}
	p, _ := Parse(b)
	if p.Mode != ModeServer || p.Version != 4 || p.Stratum != 2 || p.Leap != LeapNone {
		t.Errorf("bad header %+v", p)
	}
	if p.Origin != 42 || p.Receive != ToTimestamp(now) || p.Transmit != ToTimestamp(clock()) {
		t.Errorf("bad timestamps %+v", p)
	}
	if p.RefID != st.RefID {
		t.Errorf("refid %v", p.RefID)
	}
	// 1ms plus 100s at 15ppm
	if d := p.RootDisp.Duration(); (d - 2500*time.Microsecond).Abs() > 50*time.Microsecond {
		t.Errorf("root dispersion %v", d)
	}

	b, _ = Respond(request(3, ModeClient, 42), now, Status{}, clock)
	p, _ = Parse(b)
	if p.Leap != LeapAlarm || p.Stratum != MaxStratum || p.Version != 3 {
		t.Errorf("unsynchronized answer %+v", p)
	}

	for _, req := range [][]byte{request(4, ModeServer, 1), request(0, ModeClient, 1), request(4, ModeClient, 1)[:40]} {
		if _, ok := Respond(req, now, st, clock); ok {
			t.Errorf("answered %x", req)
		}
	}
}

func TestMonitor(t *testing.T) {
	samples := map[string]Sample{
		"bad":  {Stratum: 1, Offset: time.Second},
		"good": {Stratum: 1, Offset: time.Millisecond, Delay: 2 * time.Millisecond, RootDisp: time.Millisecond},
	}
	kernel := true
	m := &Monitor{
		Upstreams:    []string{"down", "bad", "good"},
		MaxOffset:    100 * time.Millisecond,
		MaxAge:       time.Minute,
		KernelSynced: func() bool { return kernel },
		Query: func(_ context.Context, addr string, _ time.Duration) (Sample, error) {
			s, ok := samples[addr]
			if !ok {
				return Sample{}, errors.New("timeout")
			}
			s.Addr = &net.UDPAddr{IP: net.IPv4(10, 2, 1, 123)}
			s.At = time.Now()
			return s, nil
		},
	}
	if m.Status(time.Now()).Synced {
		t.Fatal("synchronized before any check")
	}
	m.Check(context.Background())
	st := m.Status(time.Now())
	if !st.Synced || st.Upstream != "good" || st.Stratum != 2 || st.RootDisp != 2*time.Millisecond || st.RootDelay != 2*time.Millisecond {
		t.Errorf("status %+v", st)
	}
	if m.Status(time.Now().Add(2 * time.Minute)).Synced {
		t.Error("still synchronized after MaxAge")
	}
	kernel = false
	if m.Status(time.Now()).Synced {
		t.Error("synchronized while the kernel isn't")
	}
}

func TestServeAndQuery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, err := Listen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var st atomic.Pointer[Status]
	st.Store(&Status{Synced: true, Stratum: 3, RefTime: time.Now(), RootDisp: time.Millisecond})
	go func() { _ = Serve(ctx, conn, func(time.Time) Status { return *st.Load() }) }()

	s, err := Query(ctx, conn.LocalAddr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if s.Stratum != 3 || s.Offset.Abs() > 10*time.Millisecond || s.Delay > time.Second {
		t.Errorf("sample %+v", s)
	}

	st.Store(&Status{})
	if _, err := Query(ctx, conn.LocalAddr().String(), time.Second); err == nil {
		t.Error("an unsynchronized server was accepted")
	}
}
