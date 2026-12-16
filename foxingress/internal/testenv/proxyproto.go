package testenv

import (
	"encoding/binary"
	"fmt"
	"io"
	"net/netip"
)

// ProxyHeader is a decoded PROXY protocol v2 header.
//
// This is deliberately an independent implementation of the decode side: the
// production code only ever writes these headers, so parsing them back with
// hand-written code here is what makes the on-the-wire format actually
// verified rather than round-tripped through the same helper.
type ProxyHeader struct {
	Transport byte // proxy.ProxyStream or proxy.ProxyDgram
	Source    netip.AddrPort
	Dest      netip.AddrPort
}

var proxySignature = [12]byte{
	0x0D, 0x0A, 0x0D, 0x0A, 0x00, 0x0D, 0x0A, 0x51, 0x55, 0x49, 0x54, 0x0A,
}

// ParseProxyHeader reads exactly one PROXY v2 header from r, consuming no more
// bytes than the header occupies.
func ParseProxyHeader(r io.Reader) (*ProxyHeader, error) {
	var prefix [16]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil {
		return nil, fmt.Errorf("read PROXY prefix: %w", err)
	}

	if [12]byte(prefix[0:12]) != proxySignature {
		return nil, fmt.Errorf("bad PROXY signature %x", prefix[0:12])
	}
	if prefix[12] != 0x21 {
		return nil, fmt.Errorf("unexpected PROXY version/command 0x%02x, want 0x21", prefix[12])
	}

	family := prefix[13] & 0xF0
	transport := prefix[13] & 0x0F
	if transport != 0x01 && transport != 0x02 {
		return nil, fmt.Errorf("unexpected PROXY transport 0x%02x", transport)
	}

	var addrLen int
	switch family {
	case 0x10:
		addrLen = 4
	case 0x20:
		addrLen = 16
	default:
		return nil, fmt.Errorf("unexpected PROXY address family 0x%02x", family)
	}

	bodyLen := int(binary.BigEndian.Uint16(prefix[14:16]))
	if want := (addrLen + 2) * 2; bodyLen != want {
		return nil, fmt.Errorf("PROXY body length %d, want %d for family 0x%02x", bodyLen, want, family)
	}

	body := make([]byte, bodyLen)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, fmt.Errorf("read PROXY body: %w", err)
	}

	srcIP, _ := netip.AddrFromSlice(body[0:addrLen])
	dstIP, _ := netip.AddrFromSlice(body[addrLen : addrLen*2])
	srcPort := binary.BigEndian.Uint16(body[addrLen*2 : addrLen*2+2])
	dstPort := binary.BigEndian.Uint16(body[addrLen*2+2 : addrLen*2+4])

	return &ProxyHeader{
		Transport: transport,
		Source:    netip.AddrPortFrom(srcIP, srcPort),
		Dest:      netip.AddrPortFrom(dstIP, dstPort),
	}, nil
}
