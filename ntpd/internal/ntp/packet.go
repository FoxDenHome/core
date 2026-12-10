// Package ntp is a small NTP server (RFC 5905 server mode) that hands out the
// system clock, plus the client it checks that clock against upstream with.
package ntp

import (
	"encoding/binary"
	"errors"
	"time"
)

const (
	PacketSize = 48

	ModeClient = 3
	ModeServer = 4

	LeapNone   = 0
	LeapAlarm  = 3 // clock not synchronized
	MaxStratum = 16

	// log2 seconds, about 1µs
	Precision = -20
)

// Seconds from the NTP era 0 epoch (1900) to the Unix epoch
const ntpEpochOffset = 2208988800

// Timestamp is a 64-bit NTP timestamp: seconds since 1900 and a fraction.
type Timestamp uint64

func ToTimestamp(t time.Time) Timestamp {
	if t.IsZero() {
		return 0
	}
	ns := t.UnixNano()
	secs := uint64(ns/1e9) + ntpEpochOffset
	frac := (uint64(ns%1e9) << 32) / 1e9
	// The seconds wrap in 2036 (era 1), which is what the wire format does
	return Timestamp(secs<<32 | frac)
}

// Time is the time a timestamp stands for, in the NTP era closest to pivot.
func (ts Timestamp) Time(pivot time.Time) time.Time {
	secs := int64(ts >> 32)
	frac := int64(ts & 0xffffffff)
	ns := (frac * 1e9) >> 32
	unix := secs - ntpEpochOffset
	// Move into the 2^32 s era nearest the pivot
	const era = int64(1) << 32
	for unix < pivot.Unix()-era/2 {
		unix += era
	}
	for unix > pivot.Unix()+era/2 {
		unix -= era
	}
	return time.Unix(unix, ns)
}

// Short is NTP's 32-bit short format (16.16 seconds), for root delay and dispersion.
type Short uint32

func ToShort(d time.Duration) Short {
	if d < 0 {
		d = -d
	}
	v := (uint64(d) << 16) / uint64(time.Second)
	if v > 0xffffffff {
		return 0xffffffff
	}
	return Short(v)
}

func (s Short) Duration() time.Duration {
	return time.Duration((uint64(s) * uint64(time.Second)) >> 16)
}

type Packet struct {
	Leap      uint8
	Version   uint8
	Mode      uint8
	Stratum   uint8
	Poll      int8
	Precision int8
	RootDelay Short
	RootDisp  Short
	RefID     [4]byte
	RefTime   Timestamp
	Origin    Timestamp
	Receive   Timestamp
	Transmit  Timestamp
}

var ErrShort = errors.New("ntp: packet shorter than 48 bytes")

// Parse reads the header. Extension fields and MACs after it are ignored.
func Parse(b []byte) (Packet, error) {
	if len(b) < PacketSize {
		return Packet{}, ErrShort
	}
	p := Packet{
		Leap:      b[0] >> 6,
		Version:   (b[0] >> 3) & 7,
		Mode:      b[0] & 7,
		Stratum:   b[1],
		Poll:      int8(b[2]),
		Precision: int8(b[3]),
		RootDelay: Short(binary.BigEndian.Uint32(b[4:])),
		RootDisp:  Short(binary.BigEndian.Uint32(b[8:])),
		RefTime:   Timestamp(binary.BigEndian.Uint64(b[16:])),
		Origin:    Timestamp(binary.BigEndian.Uint64(b[24:])),
		Receive:   Timestamp(binary.BigEndian.Uint64(b[32:])),
		Transmit:  Timestamp(binary.BigEndian.Uint64(b[40:])),
	}
	copy(p.RefID[:], b[12:16])
	return p, nil
}

func (p Packet) Marshal() []byte {
	b := make([]byte, PacketSize)
	b[0] = p.Leap<<6 | (p.Version&7)<<3 | p.Mode&7
	b[1] = p.Stratum
	b[2] = byte(p.Poll)
	b[3] = byte(p.Precision)
	binary.BigEndian.PutUint32(b[4:], uint32(p.RootDelay))
	binary.BigEndian.PutUint32(b[8:], uint32(p.RootDisp))
	copy(b[12:16], p.RefID[:])
	binary.BigEndian.PutUint64(b[16:], uint64(p.RefTime))
	binary.BigEndian.PutUint64(b[24:], uint64(p.Origin))
	binary.BigEndian.PutUint64(b[32:], uint64(p.Receive))
	binary.BigEndian.PutUint64(b[40:], uint64(p.Transmit))
	return b
}
