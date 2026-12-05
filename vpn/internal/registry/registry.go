// Package registry treats the gateway's wg-vpn peers (WireGuard users of the
// UniFi console) as the database of VPN devices: ownership lives in the peer
// name (<device>@<owner>), addresses in the peer's interface addresses.
// Nothing else stores state, so the VPN keeps working with the portal (or
// Kanidm) down.
package registry

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/FoxDenHome/core/vpn/internal/provision"
	"github.com/FoxDenHome/core/vpn/internal/unifi"
)

// API is the subset of the UniFi client the registry needs.
type API interface {
	Networks(ctx context.Context) ([]unifi.Network, error)
	Peers(ctx context.Context, networkID string) ([]unifi.Peer, error)
	AddPeer(ctx context.Context, networkID string, p unifi.Peer) error
	UpdatePeer(ctx context.Context, networkID string, p unifi.Peer) error
	RemovePeer(ctx context.Context, networkID, id string) error
}

type Settings struct {
	// Network is the UniFi WireGuard server devices connect to.
	Network string `json:"network"`
	// MTU handed to devices (UniFi doesn't expose its tunnel MTU).
	MTU int `json:"mtu"`
	// Pool is where new devices get their IPv4 address; the IPv6 address
	// embeds it under IPv6Base (10.100.10.4 -> fd2c:f4cb:63be::a64:a04).
	Pool             netip.Prefix   `json:"pool"`
	IPv6Base         netip.Addr     `json:"ipv6_base"`
	Host             string         `json:"host"`
	DNSDomains       []string       `json:"dns_domains"`
	InternalPrefixes []netip.Prefix `json:"internal_prefixes"`
	// Networks are the UniFi networks (VLANs) offered to clients, in display
	// order, with their gateway addresses as resolvers.
	Networks []string `json:"networks"`
	// StaticNetworks are offered after Networks with fixed prefixes, for
	// what is not a gateway VLAN (e.g. sites behind the wg-s2s tunnel).
	StaticNetworks []provision.Network `json:"static_networks"`
	// SMB lists file servers; devices get the shares meant for their owner.
	SMB []SMBServer `json:"smb"`
	// Launcher is handed to every device as is.
	Launcher *provision.Launcher `json:"launcher"`
	// Expose is handed to every device as is.
	Expose *provision.Expose `json:"expose"`
}

// SMBServer is foxDen.services.ksmbd.clients from the NAS's config.
type SMBServer struct {
	Host     string     `json:"host"`
	RDMAHost string     `json:"rdmaHost"`
	Shares   []SMBShare `json:"shares"`
}

type SMBShare struct {
	Name    string   `json:"name"`
	Comment string   `json:"comment"`
	Users   []string `json:"users"` // empty: everyone
}

// sharesFor lists the shares owner may mount.
func (set Settings) sharesFor(owner string) []provision.Share {
	var out []provision.Share
	for _, srv := range set.SMB {
		for _, sh := range srv.Shares {
			if len(sh.Users) > 0 && !slices.Contains(sh.Users, owner) {
				continue
			}
			out = append(out, provision.Share{
				Name: sh.Name, Comment: sh.Comment, Host: srv.Host, RDMAHost: srv.RDMAHost,
				Home: len(sh.Users) == 1 && sh.Users[0] == owner,
			})
		}
	}
	return out
}

type Peer struct {
	ID        string
	Name      string
	Owner     string // empty: not managed by the portal (added by hand)
	PublicKey string
	Addresses []netip.Prefix
	raw       unifi.Peer
}

// Server is the WireGuard server (UniFi network) devices connect to.
type Server struct {
	ID        string
	Name      string
	PublicKey string
	Port      int
	// Addresses are the gateway's on the tunnel, with the tunnel's prefix.
	Addresses []netip.Prefix
}

type Snapshot struct {
	Server   Server
	Peers    []Peer
	networks map[string]unifi.Network
}

var deviceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

func ValidDeviceName(s string) bool { return deviceName.MatchString(s) }

func ValidPublicKey(s string) bool {
	b, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(b) == 32
}

// PeerName is the gateway's peer name for a user's device. "@" is in neither
// device nor user names, so the owner can be read back from it.
func PeerName(owner, device string) string { return device + "@" + owner }

// Device is the user-facing device name of a peer owned via the portal.
func (p Peer) Device() string {
	if d, ok := strings.CutSuffix(p.Name, "@"+p.Owner); ok && p.Owner != "" {
		return d
	}
	return p.Name
}

func parsePeer(r unifi.Peer) Peer {
	p := Peer{ID: r.ID, Name: r.Name, PublicKey: r.PublicKey, raw: r}
	if i := strings.LastIndexByte(r.Name, '@'); i > 0 && ValidDeviceName(r.Name[:i]) {
		p.Owner = r.Name[i+1:]
	}
	if a, err := netip.ParseAddr(r.InterfaceIP); err == nil {
		p.Addresses = append(p.Addresses, netip.PrefixFrom(a, a.BitLen()))
	}
	if a, err := netip.ParseAddr(r.InterfaceIPv6); err == nil {
		p.Addresses = append(p.Addresses, netip.PrefixFrom(a, a.BitLen()))
	}
	for _, a := range r.AllowedIPs {
		if pfx, err := netip.ParsePrefix(strings.TrimSpace(a)); err == nil {
			p.Addresses = append(p.Addresses, pfx)
		}
	}
	return p
}

// subnets parses a network's gateway/prefix addresses.
func subnets(n unifi.Network) []netip.Prefix {
	all := []string{n.IPSubnet}
	// A VLAN's ipv6_subnet only holds when its IPv6 is static (it may linger
	// after switching to none); a WireGuard server's always does.
	if n.VPNType != "" || n.IPv6InterfaceType == "static" {
		all = append(all, n.IPv6Subnet)
	}
	var out []netip.Prefix
	for _, s := range all {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func Read(ctx context.Context, c API, s Settings) (*Snapshot, error) {
	networks, err := c.Networks(ctx)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{networks: map[string]unifi.Network{}}
	var server *unifi.Network
	for i, n := range networks {
		if n.Name == s.Network && n.VPNType == "wireguard-server" {
			server = &networks[i]
		}
		if n.Enabled {
			snap.networks[n.Name] = n
		}
	}
	if server == nil {
		return nil, fmt.Errorf("WireGuard server %s not found", s.Network)
	}
	snap.Server = Server{
		ID: server.ID, Name: server.Name, PublicKey: server.WireGuardPublicKey,
		Port: server.LocalPort, Addresses: subnets(*server),
	}
	peers, err := c.Peers(ctx, server.ID)
	if err != nil {
		return nil, err
	}
	for _, r := range peers {
		snap.Peers = append(snap.Peers, parsePeer(r))
	}
	return snap, nil
}

func (s *Snapshot) ByKey(key string) *Peer {
	for i := range s.Peers {
		if s.Peers[i].PublicKey == key {
			return &s.Peers[i]
		}
	}
	return nil
}

func (s *Snapshot) ByName(name string) *Peer {
	for i := range s.Peers {
		if s.Peers[i].Name == name {
			return &s.Peers[i]
		}
	}
	return nil
}

func (s *Snapshot) OwnedBy(owner string) []Peer {
	var out []Peer
	for _, p := range s.Peers {
		if p.Owner == owner {
			out = append(out, p)
		}
	}
	return out
}

// NextAddresses picks the first free address of the pool.
func (s *Snapshot) NextAddresses(set Settings) (netip.Prefix, netip.Prefix, error) {
	used := map[netip.Addr]bool{}
	for _, p := range s.Peers {
		for _, a := range p.Addresses {
			used[a.Masked().Addr()] = true
		}
	}
	pool := set.Pool.Masked()
	for a := pool.Addr().Next(); pool.Contains(a.Next()); a = a.Next() { // skip network and broadcast
		if used[a] {
			continue
		}
		v4 := a.As4()
		v6 := set.IPv6Base.As16()
		copy(v6[12:], v4[:])
		return netip.PrefixFrom(a, 32), netip.PrefixFrom(netip.AddrFrom16(v6), 128), nil
	}
	return netip.Prefix{}, netip.Prefix{}, errors.New("address pool exhausted")
}

// collapse masks prefixes and drops ones covered by another.
func collapse(ps []netip.Prefix) []netip.Prefix {
	var masked []netip.Prefix
	for _, p := range ps {
		masked = append(masked, p.Masked())
	}
	var out []netip.Prefix
	for _, p := range masked {
		covered := slices.ContainsFunc(masked, func(q netip.Prefix) bool {
			return q != p && q.Bits() < p.Bits() && q.Contains(p.Addr())
		})
		if !covered && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		if a.Addr().Is4() != b.Addr().Is4() {
			if a.Addr().Is4() {
				return -1
			}
			return 1
		}
		return a.Addr().Compare(b.Addr())
	})
	return out
}

func hosts(ps []netip.Prefix) []netip.Addr {
	var out []netip.Addr
	for _, p := range ps {
		out = append(out, p.Addr())
	}
	return out
}

// Config builds the provisioning handed to p, or nil if it gets none.
func (s *Snapshot) Config(p Peer, set Settings) *provision.Config {
	var addrs []netip.Prefix
	for _, a := range p.Addresses {
		if a.IsSingleIP() {
			addrs = append(addrs, a)
		}
	}
	if len(addrs) == 0 {
		return nil
	}
	vpn := s.Server.Addresses
	cfg := &provision.Config{
		Version:   provision.Version,
		Name:      p.Name,
		Addresses: addrs,
		MTU:       set.MTU,
		Server: provision.Server{
			PublicKey:    s.Server.PublicKey,
			PresharedKey: p.raw.PresharedKey,
			Host:         set.Host,
			Port:         uint16(s.Server.Port),
		},
		DNS:              provision.DNS{Servers: hosts(vpn), Domains: set.DNSDomains},
		Shares:           set.sharesFor(p.Owner),
		Launcher:         set.Launcher,
		Expose:           set.Expose,
		VPNPrefixes:      collapse(vpn),
		InternalPrefixes: set.InternalPrefixes,
	}
	for _, name := range set.Networks {
		n, ok := s.networks[name]
		if !ok {
			continue
		}
		gw := subnets(n)
		if len(gw) == 0 {
			continue
		}
		cfg.Networks = append(cfg.Networks, provision.Network{Name: name, Prefixes: collapse(gw), DNS: hosts(gw)})
	}
	cfg.Networks = append(cfg.Networks, set.StaticNetworks...)
	return cfg
}

// Upsert registers key as owner's device, replacing the key of an existing
// device of the same name (keeping its addresses) or allocating new ones.
// It returns the peer to write (no ID: a new one).
func (s *Snapshot) Upsert(set Settings, owner, device, key string) (unifi.Peer, error) {
	if !ValidDeviceName(device) {
		return unifi.Peer{}, errors.New("device names are 1-31 lowercase letters, digits and dashes")
	}
	if !ValidPublicKey(key) {
		return unifi.Peer{}, errors.New("that is not a WireGuard public key")
	}
	name := PeerName(owner, device)
	if other := s.ByKey(key); other != nil && other.Name != name {
		if other.Owner == owner {
			return unifi.Peer{}, fmt.Errorf("this key is already registered as your device %q", other.Device())
		}
		return unifi.Peer{}, errors.New("this key is already registered to someone else")
	}
	if existing := s.ByName(name); existing != nil {
		if existing.Owner != owner {
			return unifi.Peer{}, fmt.Errorf("peer name %q is taken", name)
		}
		p := existing.raw
		p.PublicKey = key
		return p, nil
	}
	v4, v6, err := s.NextAddresses(set)
	if err != nil {
		return unifi.Peer{}, err
	}
	return unifi.Peer{
		Name:          name,
		PublicKey:     key,
		InterfaceIP:   v4.Addr().String(),
		InterfaceIPv6: v6.Addr().String(),
		AllowedIPs:    []string{},
	}, nil
}

// Enroll is Upsert for a device that proved it holds key. If the key is on
// another of the owner's devices, it moves there: that entry is removed
// (removeID), which is how a misclicked registration is fixed. The caller
// removes first, then applies, since keys must be unique.
func (s *Snapshot) Enroll(set Settings, owner, device, key string) (removeID string, peer unifi.Peer, err error) {
	name := PeerName(owner, device)
	other := s.ByKey(key)
	if other == nil || other.Name == name {
		peer, err = s.Upsert(set, owner, device, key)
		return "", peer, err
	}
	if other.Owner != owner {
		return "", unifi.Peer{}, errors.New("this key is already registered to someone else")
	}
	rest := *s
	rest.Peers = slices.DeleteFunc(slices.Clone(s.Peers), func(p Peer) bool { return p.ID == other.ID })
	peer, err = rest.Upsert(set, owner, device, key)
	if err != nil {
		return "", unifi.Peer{}, err
	}
	return other.ID, peer, nil
}

// Apply writes peer to the server: an update if it has an ID, else an add.
func (s *Snapshot) Apply(ctx context.Context, c API, peer unifi.Peer) error {
	if peer.ID == "" {
		return c.AddPeer(ctx, s.Server.ID, peer)
	}
	return c.UpdatePeer(ctx, s.Server.ID, peer)
}

func (s *Snapshot) Remove(ctx context.Context, c API, id string) error {
	return c.RemovePeer(ctx, s.Server.ID, id)
}

// Describe lists a peer's addresses, for messages.
func Describe(peer unifi.Peer) string {
	return strings.Join(slices.DeleteFunc([]string{peer.InterfaceIP, peer.InterfaceIPv6}, func(s string) bool { return s == "" }), ", ")
}
