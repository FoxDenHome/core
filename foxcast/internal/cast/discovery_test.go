package cast

import (
	"net"
	"testing"

	"github.com/grandcat/zeroconf"
)

func TestParseServiceEntry(t *testing.T) {
	// The TXT keys a Chromecast advertises (see docs/13-google-cast.md), with
	// representative values.
	entry := zeroconf.NewServiceEntry(`Chromecast-HD-0123456789abcdef0123456789abcdef`, serviceType, "local.")
	entry.Port = 8009
	entry.AddrIPv4 = []net.IP{net.ParseIP("192.168.1.50")}
	entry.Text = []string{
		"id=0123456789abcdef0123456789abcdef",
		"cd=ABCDEF0123456789ABCDEF0123456789",
		"rm=",
		"ve=05",
		"md=Chromecast HD",
		"ic=/setup/icon.png",
		"fn=Living Room TV",
		"ca=465413",
		"st=0",
		"bs=FA8FCA000000",
		"nf=1",
		"rs=",
	}
	d, ok := parseServiceEntry(entry)
	if !ok {
		t.Fatal("parseServiceEntry rejected the entry")
	}
	if d.Name != "Living Room TV" || d.Model != "Chromecast HD" || d.ID != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("identity = %+v", d)
	}
	if d.Addr() != "192.168.1.50:8009" {
		t.Fatalf("Addr = %s", d.Addr())
	}
	if !d.HasVideo() || d.IsGroup() {
		t.Fatalf("capabilities 0x%x: video %v group %v", d.Capabilities, d.HasVideo(), d.IsGroup())
	}
}

func TestParseServiceEntryGroup(t *testing.T) {
	entry := zeroconf.NewServiceEntry(`Google-Cast-Group-abc`, serviceType, "local.")
	entry.Port = 32187
	entry.AddrIPv6 = []net.IP{net.ParseIP("fd00::5")}
	entry.Text = []string{"fn=Downstairs", "md=Google Cast Group", "ca=2084"}
	d, ok := parseServiceEntry(entry)
	if !ok {
		t.Fatal("parseServiceEntry rejected the entry")
	}
	if d.Addr() != "[fd00::5]:32187" || d.HasVideo() || !d.IsGroup() {
		t.Fatalf("group = %+v", d)
	}
}

func TestParseServiceEntryWithoutAddress(t *testing.T) {
	if _, ok := parseServiceEntry(zeroconf.NewServiceEntry("x", serviceType, "local.")); ok {
		t.Fatal("accepted an entry without addresses")
	}
}
