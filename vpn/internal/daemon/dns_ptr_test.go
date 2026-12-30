package daemon

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestReverseName(t *testing.T) {
	for in, want := range map[string]string{
		"10.2.0.1":            "1.0.2.10.in-addr.arpa.",
		"fd2c:f4cb:63be:2::1": "1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.2.0.0.0.e.b.3.6.b.c.4.f.c.2.d.f.ip6.arpa.",
	} {
		if got := reverseName(netip.MustParseAddr(in)); got != want {
			t.Errorf("reverseName(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestInDomains(t *testing.T) {
	domains := []string{"foxden.network", "10.in-addr.arpa"}
	for name, want := range map[string]bool{
		"router.foxden.network.": true,
		"foxden.network":         true,
		"UNIFI.FoxDen.Network":   true,
		"evilfoxden.network":     false,
		"1.0.2.10.in-addr.arpa":  false, // reverse zones prove nothing
		"router.hotel.lan":       false,
	} {
		if got := inDomains(name, domains); got != want {
			t.Errorf("inDomains(%q) = %v", name, got)
		}
	}
}

// TestQueryPTR runs against a tiny resolver that names 10.2.0.1.
func TestQueryPTR(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) != nil || len(q.Questions) != 1 {
				continue
			}
			res := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true}, Questions: q.Questions}
			if q.Questions[0].Type == dnsmessage.TypePTR && q.Questions[0].Name.String() == "1.0.2.10.in-addr.arpa." {
				res.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET},
					Body:   &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName("router.foxden.network.")},
				}}
			}
			b, _ := res.Pack()
			_, _ = pc.WriteTo(b, from)
		}
	}()
	server := netip.MustParseAddrPort(pc.LocalAddr().String())
	ctx := context.Background()
	if got := queryPTR(ctx, server, "", netip.MustParseAddr("10.2.0.1"), time.Second); !slices.Equal(got, []string{"router.foxden.network"}) {
		t.Fatalf("PTR 10.2.0.1 = %v", got)
	}
	if got := queryPTR(ctx, server, "", netip.MustParseAddr("10.2.0.2"), time.Second); got != nil {
		t.Fatalf("PTR 10.2.0.2 = %v", got)
	}
}
