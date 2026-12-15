// Package stun answers STUN binding requests (RFC 8489) over UDP: the
// sender's address as this server sees it, which is all a WebRTC peer needs
// from a STUN server to learn its public address. Nothing else of STUN is
// here (no TURN, no authentication).
package stun

import (
	"encoding/binary"
	"errors"
	"log"
	"net"
	"net/netip"
)

const (
	magicCookie     = 0x2112a442
	bindingRequest  = 0x0001
	bindingResponse = 0x0101
	attrMapped      = 0x0001
	attrXorMapped   = 0x0020
	attrSoftware    = 0x8022
	headerLen       = 20
)

var software = []byte("foxden-netplay")

// Answer returns the response to packet `req` from `from`, or nil if `req`
// isn't a binding request.
func Answer(req []byte, from netip.AddrPort) []byte {
	if len(req) < headerLen || req[0]&0xc0 != 0 ||
		binary.BigEndian.Uint16(req[0:2]) != bindingRequest ||
		binary.BigEndian.Uint32(req[4:8]) != magicCookie ||
		int(binary.BigEndian.Uint16(req[2:4])) != len(req)-headerLen {
		return nil
	}
	addr := from.Addr().Unmap()
	ip := addr.AsSlice()
	family := byte(0x01)
	if addr.Is6() {
		family = 0x02
	}
	port := from.Port()

	resp := make([]byte, headerLen, 128)
	binary.BigEndian.PutUint16(resp[0:2], bindingResponse)
	copy(resp[4:20], req[4:20]) // the cookie and the transaction id

	// XOR-MAPPED-ADDRESS: the port and address XORed with the cookie (and,
	// for IPv6, the transaction id after it), as RFC 8489 says.
	xip := make([]byte, len(ip))
	for i := range ip {
		xip[i] = ip[i] ^ resp[4+i]
	}
	resp = appendAddr(resp, attrXorMapped, family, port^uint16(magicCookie>>16), xip)
	// MAPPED-ADDRESS, for RFC 3489 clients.
	resp = appendAddr(resp, attrMapped, family, port, ip)
	resp = appendAttr(resp, attrSoftware, software)
	binary.BigEndian.PutUint16(resp[2:4], uint16(len(resp)-headerLen))
	return resp
}

func appendAddr(b []byte, typ uint16, family byte, port uint16, ip []byte) []byte {
	v := make([]byte, 4, 4+len(ip))
	v[1] = family
	binary.BigEndian.PutUint16(v[2:4], port)
	return appendAttr(b, typ, append(v, ip...))
}

func appendAttr(b []byte, typ uint16, v []byte) []byte {
	b = binary.BigEndian.AppendUint16(b, typ)
	b = binary.BigEndian.AppendUint16(b, uint16(len(v)))
	b = append(b, v...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

// Serve answers binding requests on `conn` until it closes.
func Serve(conn *net.UDPConn) error {
	buf := make([]byte, 1500)
	for {
		n, from, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		if resp := Answer(buf[:n], from); resp != nil {
			if _, err := conn.WriteToUDPAddrPort(resp, from); err != nil {
				log.Printf("stun: answering %s: %v", from, err)
			}
		}
	}
}
