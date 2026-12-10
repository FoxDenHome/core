package ntp

import (
	"context"
	"errors"
	"log"
	"net"
	"time"
)

// Respond builds the answer to a client request received at recv, or false
// for anything that isn't one (other modes, short packets, our own replies).
func Respond(req []byte, recv time.Time, st Status, now func() time.Time) ([]byte, bool) {
	p, err := Parse(req)
	if err != nil || p.Mode != ModeClient || p.Version < 1 || p.Version > 4 {
		return nil, false
	}
	resp := Packet{
		Version:   p.Version,
		Mode:      ModeServer,
		Poll:      min(max(p.Poll, 4), 17),
		Precision: Precision,
		Origin:    p.Transmit,
		Receive:   ToTimestamp(recv),
	}
	if st.Synced {
		resp.Leap = st.Leap
		resp.Stratum = st.Stratum
		resp.RefID = st.RefID
		resp.RefTime = ToTimestamp(st.RefTime)
		resp.RootDelay = ToShort(st.RootDelay)
		resp.RootDisp = ToShort(st.RootDisp + time.Duration(Phi*float64(recv.Sub(st.RefTime))))
	} else {
		resp.Leap = LeapAlarm
		resp.Stratum = MaxStratum
		resp.RootDisp = ToShort(16 * time.Second)
	}
	resp.Transmit = ToTimestamp(now())
	return resp.Marshal(), true
}

// Serve answers requests on conn until ctx is done or conn is closed.
func Serve(ctx context.Context, conn net.PacketConn, status func(time.Time) Status) error {
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	buf := make([]byte, 1024)
	for {
		n, addr, err := conn.ReadFrom(buf)
		recv := time.Now()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return ctx.Err()
			}
			log.Printf("%s: %v", conn.LocalAddr(), err)
			continue
		}
		// Port 0 can't be answered. (Only client requests are, so two servers
		// can't keep answering each other.)
		if ua, ok := addr.(*net.UDPAddr); !ok || ua.Port == 0 {
			continue
		}
		resp, ok := Respond(buf[:n], recv, status(recv), time.Now)
		if !ok {
			continue
		}
		if _, err := conn.WriteTo(resp, addr); err != nil {
			log.Printf("%s: reply to %s: %v", conn.LocalAddr(), addr, err)
		}
	}
}
