package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/FoxDenHome/core/vpn/internal/provision"
	"github.com/FoxDenHome/core/vpn/internal/registry/registrytest"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func settings() Settings {
	return Settings{
		Network:          "wg-vpn",
		MTU:              1280,
		Pool:             netip.MustParsePrefix("10.100.10.0/24"),
		IPv6Base:         netip.MustParseAddr("fd2c:f4cb:63be::"),
		Host:             "vpn.foxden.network",
		InternalPrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		Networks:         []string{"mgmt", "lan", "retro", "missing"},
		StaticNetworks:   []provision.Network{{Name: "s2s", Prefixes: []netip.Prefix{netip.MustParsePrefix("10.99.0.0/16")}}},
	}
}

func key() string {
	k, _ := wgtypes.GeneratePrivateKey()
	return k.PublicKey().String()
}

func adminPeer(f *registrytest.Console, name string, n int) {
	f.AddPeerDirect(name, key(), fmt.Sprintf("10.100.10.%d", n), fmt.Sprintf("fd2c:f4cb:63be::a64:a%02x", n))
}

func upsert(t *testing.T, f *registrytest.Console, owner, device, k string) error {
	t.Helper()
	ctx := context.Background()
	snap, err := Read(ctx, f, settings())
	if err != nil {
		t.Fatal(err)
	}
	peer, err := snap.Upsert(settings(), owner, device, k)
	if err != nil {
		return err
	}
	return snap.Apply(ctx, f, peer)
}

func read(t *testing.T, f *registrytest.Console) *Snapshot {
	t.Helper()
	snap, err := Read(context.Background(), f, settings())
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestUpsertAllocatesFirstFree(t *testing.T) {
	f := registrytest.New()
	adminPeer(f, "fennec", 1)
	adminPeer(f, "capefox", 2)
	adminPeer(f, "laptop@wizzy", 4)

	if err := upsert(t, f, "dori", "laptop", key()); err != nil {
		t.Fatal(err)
	}
	p := read(t, f).ByName("laptop@dori")
	if p == nil || p.Owner != "dori" || p.Device() != "laptop" {
		t.Fatalf("peer not registered: %+v", p)
	}
	want := []netip.Prefix{netip.MustParsePrefix("10.100.10.3/32"), netip.MustParsePrefix("fd2c:f4cb:63be::a64:a03/128")}
	if !slices.Equal(p.Addresses, want) {
		t.Fatalf("addresses = %v, want %v", p.Addresses, want)
	}
}

func TestUpsertOverwritesOwnDevice(t *testing.T) {
	f := registrytest.New()
	if err := upsert(t, f, "dori", "laptop", key()); err != nil {
		t.Fatal(err)
	}
	before := read(t, f).ByName("laptop@dori")
	newKey := key()
	if err := upsert(t, f, "dori", "laptop", newKey); err != nil {
		t.Fatal(err)
	}
	snap := read(t, f)
	after := snap.ByName("laptop@dori")
	if len(snap.Peers) != 1 || after.PublicKey != newKey || !slices.Equal(after.Addresses, before.Addresses) {
		t.Fatalf("overwrite did not keep the device: %+v", snap.Peers)
	}
}

func TestUpsertRejects(t *testing.T) {
	f := registrytest.New()
	adminPeer(f, "fennec", 1)
	fennecKey := read(t, f).ByName("fennec").PublicKey
	k := key()
	if err := upsert(t, f, "dori", "laptop", k); err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct{ owner, device, key, want string }{
		"someone else's key": {"wizzy", "laptop", k, "someone else"},
		"admin peer's key":   {"dori", "pc", fennecKey, "someone else"},
		"own key twice":      {"dori", "pc", k, `your device "laptop"`},
		"bad name":           {"dori", "Laptop!", key(), "device names"},
		"bad key":            {"dori", "pc", "nope", "not a WireGuard"},
	} {
		err := upsert(t, f, c.owner, c.device, c.key)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want error containing %q", name, err, c.want)
		}
	}
}

func TestPoolExhaustion(t *testing.T) {
	f := registrytest.New()
	set := settings()
	set.Pool = netip.MustParsePrefix("10.100.10.0/30") // .1 and .2 only
	snap := read(t, f)
	for _, dev := range []string{"a", "b"} {
		peer, err := snap.Upsert(set, "dori", dev, key())
		if err != nil {
			t.Fatal(err)
		}
		if err := snap.Apply(context.Background(), f, peer); err != nil {
			t.Fatal(err)
		}
		snap = read(t, f)
	}
	if _, err := snap.Upsert(set, "dori", "c", key()); err == nil {
		t.Fatal("pool should be exhausted")
	}
}

func TestConfig(t *testing.T) {
	f := registrytest.New()
	if err := upsert(t, f, "dori", "laptop", key()); err != nil {
		t.Fatal(err)
	}
	snap := read(t, f)
	cfg := snap.Config(*snap.ByName("laptop@dori"), settings())
	if cfg == nil {
		t.Fatal("no config")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	// mgmt is disabled on the console, missing isn't there at all
	var names []string
	for _, n := range cfg.Networks {
		names = append(names, n.Name)
	}
	if !slices.Equal(names, []string{"lan", "retro", "s2s"}) {
		t.Fatalf("networks = %+v", cfg.Networks)
	}
	got := fmt.Sprint(cfg.Networks[0].Prefixes, cfg.Networks[0].DNS, cfg.Networks[1].Prefixes, cfg.VPNPrefixes, cfg.DNS.Servers)
	want := "[10.2.0.0/16 fd2c:f4cb:63be:2::/64] [10.2.0.1 fd2c:f4cb:63be:2::1] [10.51.0.0/16] [10.100.0.0/20 fd2c:f4cb:63be::a64:0/112] [10.100.0.1 fd2c:f4cb:63be::a64:1]"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if cfg.MTU != 1280 || cfg.Server.Port != 13231 || cfg.Server.PublicKey != f.ServerKey.PublicKey().String() {
		t.Fatalf("server = %+v, mtu %d", cfg.Server, cfg.MTU)
	}
}

func enroll(t *testing.T, f *registrytest.Console, owner, device, k string) error {
	t.Helper()
	ctx := context.Background()
	snap := read(t, f)
	removeID, peer, err := snap.Enroll(settings(), owner, device, k)
	if err != nil {
		return err
	}
	if removeID != "" {
		if err := snap.Remove(ctx, f, removeID); err != nil {
			return err
		}
	}
	return snap.Apply(ctx, f, peer)
}

func TestEnrollMovesOwnKey(t *testing.T) {
	f := registrytest.New()
	laptop, desktop := key(), key()
	if err := upsert(t, f, "dori", "laptop", laptop); err != nil {
		t.Fatal(err)
	}
	if err := upsert(t, f, "dori", "desktop", desktop); err != nil {
		t.Fatal(err)
	}
	// The desktop was misregistered as the laptop: its key replaced the
	// laptop's. Re-registering it as the desktop moves the key back.
	if err := enroll(t, f, "dori", "laptop", desktop); err != nil {
		t.Fatal(err)
	}
	if err := enroll(t, f, "dori", "desktop", desktop); err != nil {
		t.Fatal(err)
	}
	snap := read(t, f)
	if snap.ByName("desktop@dori") == nil || snap.ByName("desktop@dori").PublicKey != desktop {
		t.Fatalf("desktop: %+v", snap.ByName("desktop@dori"))
	}
	if snap.ByName("laptop@dori") != nil {
		t.Fatal("the entry the key moved away from must be gone, not left with a stale key")
	}

	// A new device name works the same way, and others' keys still never move.
	if err := enroll(t, f, "dori", "pc", desktop); err != nil {
		t.Fatal(err)
	}
	if read(t, f).ByName("desktop@dori") != nil || read(t, f).ByName("pc@dori") == nil {
		t.Fatal("key did not move to the new device")
	}
	if err := enroll(t, f, "wizzy", "laptop", desktop); err == nil || !strings.Contains(err.Error(), "someone else") {
		t.Fatalf("moved another user's key: %v", err)
	}
}

func TestSharesPerOwner(t *testing.T) {
	set := settings()
	set.SMB = []SMBServer{{Host: "nas.foxden.network", RDMAHost: "nas-smb.foxden.network", Shares: []SMBShare{
		{Name: "doridian", Users: []string{"doridian"}},
		{Name: "wizzy", Users: []string{"wizzy"}},
		{Name: "share", Comment: "NAS share"},
	}}}
	f := registrytest.New()
	if err := upsert(t, f, "doridian", "fennec", key()); err != nil {
		t.Fatal(err)
	}
	adminPeer(f, "old", 9)
	snap := read(t, f)
	names := func(p *Peer) (out []string) {
		for _, s := range snap.Config(*p, set).Shares {
			out = append(out, fmt.Sprintf("%s@%s/%s home=%v", s.Name, s.Host, s.RDMAHost, s.Home))
		}
		return
	}
	got := names(snap.ByName("fennec@doridian"))
	want := []string{"doridian@nas.foxden.network/nas-smb.foxden.network home=true", "share@nas.foxden.network/nas-smb.foxden.network home=false"}
	if !slices.Equal(got, want) {
		t.Fatalf("owner's shares = %v", got)
	}
	if got := names(snap.ByName("old")); !slices.Equal(got, []string{"share@nas.foxden.network/nas-smb.foxden.network home=false"}) {
		t.Fatalf("ownerless peer's shares = %v", got)
	}
}

func TestLauncher(t *testing.T) {
	// As vpn-portal.nix writes it.
	set := settings()
	if err := json.Unmarshal([]byte(`{"launcher": {"jit_radius": "https://radius.auth.foxden.network", "hosts": [
		{"name": "bengalfox", "ssh": "bengalfox.foxden.network", "kvm": {"host": "kvm-rack.foxden.network", "port": 3}},
		{"name": "ups-rack", "web": {"url": "https://ups-rack.foxden.network/", "radius": true}}
	]}}`), &set); err != nil {
		t.Fatal(err)
	}
	f := registrytest.New()
	if err := upsert(t, f, "doridian", "fennec", key()); err != nil {
		t.Fatal(err)
	}
	snap := read(t, f)
	b, err := json.Marshal(snap.Config(*snap.ByName("fennec@doridian"), set))
	if err != nil {
		t.Fatal(err)
	}
	var cfg provision.Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	l := cfg.Launcher
	if l == nil || l.JITRadius != "https://radius.auth.foxden.network" || len(l.Hosts) != 2 {
		t.Fatalf("launcher = %+v", l)
	}
	if h := l.Hosts[0]; h.SSH != "bengalfox.foxden.network" || h.Web != nil || h.KVM == nil || *h.KVM != (provision.KVM{Host: "kvm-rack.foxden.network", Port: 3}) {
		t.Fatalf("bengalfox = %+v", h)
	}
	if h := l.Hosts[1]; h.SSH != "" || h.KVM != nil || h.Web == nil || !h.Web.Radius || h.Web.URL != "https://ups-rack.foxden.network/" {
		t.Fatalf("ups-rack = %+v", h)
	}
}

func TestOwnerFromName(t *testing.T) {
	f := registrytest.New()
	adminPeer(f, "fennec", 1)             // added by hand: no owner
	adminPeer(f, "my-pc@dori.fox", 2)     // owners may have dots and dashes
	adminPeer(f, "Not A Device@wizzy", 3) // not a portal device name
	snap := read(t, f)
	for name, want := range map[string][2]string{
		"fennec":             {"", "fennec"},
		"my-pc@dori.fox":     {"dori.fox", "my-pc"},
		"Not A Device@wizzy": {"", "Not A Device@wizzy"},
	} {
		p := snap.ByName(name)
		if p == nil || p.Owner != want[0] || p.Device() != want[1] {
			t.Errorf("%s: %+v", name, p)
		}
	}
}

// Replacing a key keeps whatever else the console has on the peer.
func TestUpsertKeepsPeer(t *testing.T) {
	f := registrytest.New()
	if err := upsert(t, f, "dori", "laptop", key()); err != nil {
		t.Fatal(err)
	}
	f.List[0].PresharedKey = "psk"
	newKey := key()
	if err := upsert(t, f, "dori", "laptop", newKey); err != nil {
		t.Fatal(err)
	}
	if len(f.List) != 1 || f.List[0].PresharedKey != "psk" || f.List[0].PublicKey != newKey || f.Ops[len(f.Ops)-1] != "update" {
		t.Fatalf("peers = %+v, ops = %v", f.List, f.Ops)
	}
}
