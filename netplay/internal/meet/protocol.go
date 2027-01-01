// Package meet brings the players of TerranDomain together over the internet (its docs/NETWORK.md, "Over the internet"): a
// list of open games, the addresses by which a guest and a host try to reach each other, and the way through here where they
// can't, or where one is a browser. It knows nothing of the game. Datagrams come by UDP, or each as a message of a WebSocket.
//
// It is TerranDomain's server/internal/meet; FoxDen/core's netplay/internal/meet is a copy.
package meet

import (
	"encoding/binary"
	"errors"
)

// A datagram is "TD", the version, a kind, and what the kind has. Numbers are little-endian, a text is a byte for its
// length and the text. The kinds below 64 are the game's own (port/network/Network.cpp), which the server never reads.
const protocolVersion = 3

const (
	kindOpen    = 64 // host: u64 proof, u64 room, u8 whether it's listed, the game's name, the game's version
	kindOpened  = 65 // to the host: u64 room, its code, its address as seen from here
	kindClose   = 66 // host: u64 room
	kindList    = 67 // anybody: u64 proof, u32 a number, u16 from which game on
	kindGames   = 68 // the answer: u32 the number, u16 from which, u16 how many there are, each's code, name and version
	kindAsk     = 69 // guest: u64 proof, u64 client, a game's code
	kindMeet    = 70 // to the guest and the host: u64 client, u8 whether there is such a game, the other's address
	kindThrough = 71 // either, and on to the other: u64 client, a whole datagram of the game's
	kindProve   = 72 // to anybody: u64 what to send as the proof, as what came didn't have it
)

const (
	headerSize      = 4
	largestDatagram = 1200 // that a browser's connection takes on any network
	longestName     = 64
	longestVersion  = 48
	codeLength      = 10
)

var errShort = errors.New("too short")

type writer []byte

func begin(kind byte) writer { return writer{'T', 'D', protocolVersion, kind} }

func (w *writer) u8(v byte)    { *w = append(*w, v) }
func (w *writer) u16(v uint16) { *w = binary.LittleEndian.AppendUint16(*w, v) }
func (w *writer) u32(v uint32) { *w = binary.LittleEndian.AppendUint32(*w, v) }
func (w *writer) u64(v uint64) { *w = binary.LittleEndian.AppendUint64(*w, v) }
func (w *writer) text(v string) {
	w.u8(byte(len(v)))
	*w = append(*w, v...)
}

// A reader gives zeros once something was missing, and says so in err.
type reader struct {
	rest []byte
	err  error
}

func (r *reader) take(n int) []byte {
	if r.err != nil || len(r.rest) < n {
		r.err = errShort
		return make([]byte, n)
	}
	taken := r.rest[:n]
	r.rest = r.rest[n:]
	return taken
}

func (r *reader) u8() byte    { return r.take(1)[0] }
func (r *reader) u16() uint16 { return binary.LittleEndian.Uint16(r.take(2)) }
func (r *reader) u32() uint32 { return binary.LittleEndian.Uint32(r.take(4)) }
func (r *reader) u64() uint64 { return binary.LittleEndian.Uint64(r.take(8)) }

// text takes one of at most so many bytes, all of them printable, as others will see it.
func (r *reader) text(longest int) string {
	text := r.take(int(r.u8()))
	if r.err == nil && len(text) > longest {
		r.err = errors.New("too long")
	}
	for _, c := range text {
		if c < 0x20 || c == 0x7f {
			r.err = errors.New("not a text")
		}
	}
	return string(text)
}
