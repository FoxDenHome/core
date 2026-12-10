package ntp

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"log"
	"net"
	"sync/atomic"
	"time"
)

// Phi is RFC 5905's frequency tolerance: how fast dispersion grows (15 ppm).
const Phi = 15e-6

// Sample is one exchange with an upstream server.
type Sample struct {
	Addr      *net.UDPAddr
	Leap      uint8
	Stratum   uint8
	RootDelay time.Duration
	RootDisp  time.Duration
	// Of the system clock against the upstream (positive: we're behind)
	Offset time.Duration
	Delay  time.Duration
	At     time.Time
}

// Query does one SNTP exchange with addr (host or host:port, port 123 by default).
func Query(ctx context.Context, addr string, timeout time.Duration) (Sample, error) {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, "123")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return Sample{}, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	t1 := time.Now()
	req := Packet{Version: 4, Mode: ModeClient, Transmit: ToTimestamp(t1)}
	if _, err := conn.Write(req.Marshal()); err != nil {
		return Sample{}, err
	}
	buf := make([]byte, 1024)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return Sample{}, err
		}
		t4 := time.Now()
		resp, err := Parse(buf[:n])
		// Not an answer to this request (a stray or late one): keep waiting
		if err != nil || resp.Mode != ModeServer || resp.Origin != req.Transmit {
			continue
		}
		return sampleOf(conn.RemoteAddr().(*net.UDPAddr), resp, t1, t4)
	}
}

func sampleOf(addr *net.UDPAddr, resp Packet, t1, t4 time.Time) (Sample, error) {
	if resp.Stratum == 0 {
		return Sample{}, fmt.Errorf("kiss-o'-death %q", resp.RefID[:])
	}
	if resp.Leap == LeapAlarm || resp.Stratum >= MaxStratum {
		return Sample{}, errors.New("upstream isn't synchronized")
	}
	if resp.Transmit == 0 {
		return Sample{}, errors.New("no transmit timestamp")
	}
	t2 := resp.Receive.Time(t1)
	t3 := resp.Transmit.Time(t1)
	return Sample{
		Addr:      addr,
		Leap:      resp.Leap,
		Stratum:   resp.Stratum,
		RootDelay: resp.RootDelay.Duration(),
		RootDisp:  resp.RootDisp.Duration(),
		Offset:    (t2.Sub(t1) + t3.Sub(t4)) / 2,
		// t4-t1 on the monotonic clock
		Delay: max(t4.Sub(t1)-t3.Sub(t2), 0),
		At:    t4,
	}, nil
}

// RefID of an upstream, as a server of the next stratum names it: its IPv4
// address, or the first 4 bytes of the MD5 of its IPv6 address.
func RefID(ip net.IP) [4]byte {
	var id [4]byte
	if v4 := ip.To4(); v4 != nil {
		copy(id[:], v4)
		return id
	}
	sum := md5.Sum(ip.To16())
	copy(id[:], sum[:4])
	return id
}

// Status is what the server tells clients about its clock.
type Status struct {
	Synced    bool
	Leap      uint8
	Stratum   uint8
	RefID     [4]byte
	RefTime   time.Time
	RootDelay time.Duration
	// At RefTime; it grows by Phi from then on
	RootDisp time.Duration
	Upstream string
	Offset   time.Duration
}

// Monitor checks the system clock against the upstreams, in order, and keeps
// the Status of the first one that answers and agrees with it. The clock
// itself is disciplined by someone else (on the console, systemd-timesyncd),
// so this only vouches for it, or not.
type Monitor struct {
	Upstreams []string
	Poll      time.Duration
	Timeout   time.Duration
	// The system clock may be this far off an upstream to be served
	MaxOffset time.Duration
	// Without a good sample for this long, the clock counts as unsynchronized
	MaxAge time.Duration
	// Whether the kernel thinks the clock is synchronized (adjtimex)
	KernelSynced func() bool
	Query        func(ctx context.Context, addr string, timeout time.Duration) (Sample, error)

	last   atomic.Pointer[Status]
	synced atomic.Bool
}

func (m *Monitor) Run(ctx context.Context) {
	t := time.NewTicker(m.Poll)
	defer t.Stop()
	for {
		m.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Check polls the upstreams once.
func (m *Monitor) Check(ctx context.Context) {
	query := m.Query
	if query == nil {
		query = Query
	}
	for _, up := range m.Upstreams {
		s, err := query(ctx, up, m.Timeout)
		if err == nil && (s.Offset > m.MaxOffset || s.Offset < -m.MaxOffset) {
			err = fmt.Errorf("system clock is %v off", s.Offset)
		}
		if err == nil && s.Stratum+1 >= MaxStratum {
			err = fmt.Errorf("stratum %d is too high", s.Stratum)
		}
		if err != nil {
			log.Printf("upstream %s: %v", up, err)
			continue
		}
		prev := m.last.Load()
		st := &Status{
			Synced:    true,
			Leap:      s.Leap,
			Stratum:   s.Stratum + 1,
			RefID:     RefID(s.Addr.IP),
			RefTime:   s.At,
			RootDelay: s.RootDelay + s.Delay,
			RootDisp:  s.RootDisp + s.Offset.Abs(),
			Upstream:  up,
			Offset:    s.Offset,
		}
		m.last.Store(st)
		if prev == nil || prev.Upstream != up {
			log.Printf("upstream %s (%s, stratum %d), offset %v, delay %v", up, s.Addr.IP, s.Stratum, s.Offset, s.Delay)
		}
		return
	}
	log.Printf("no usable upstream")
}

// Status at now: unsynchronized once the last good sample is older than
// MaxAge or the kernel says so.
func (m *Monitor) Status(now time.Time) Status {
	st := m.status(now)
	if was := m.synced.Swap(st.Synced); was != st.Synced {
		if st.Synced {
			log.Printf("serving time (stratum %d)", st.Stratum)
		} else {
			log.Printf("clock unsynchronized, telling clients so")
		}
	}
	return st
}

func (m *Monitor) status(now time.Time) Status {
	last := m.last.Load()
	if last == nil || now.Sub(last.RefTime) > m.MaxAge {
		return Status{}
	}
	if m.KernelSynced != nil && !m.KernelSynced() {
		return Status{}
	}
	return *last
}
