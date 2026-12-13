// Package registrytest provides a fake UniFi console for tests.
package registrytest

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/FoxDenHome/core/vpn/internal/unifi"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

const ServerID = "wg-vpn-id"

// Console is an in-memory UniFi console with one WireGuard server (wg-vpn)
// and a few VLANs.
type Console struct {
	Nets []unifi.Network
	List []unifi.Peer
	// ServerKey is wg-vpn's private key, which the real console never hands out.
	ServerKey wgtypes.Key
	NextID    int
	Ops       []string
}

func New() *Console {
	server, _ := wgtypes.GeneratePrivateKey()
	return &Console{
		ServerKey: server,
		Nets: []unifi.Network{
			{ID: ServerID, Name: "wg-vpn", Purpose: "remote-user-vpn", Enabled: true, VPNType: "wireguard-server",
				IPSubnet: "10.100.0.1/20", IPv6Subnet: "fd2c:f4cb:63be::a64:1/112", LocalPort: 13231,
				WireGuardPublicKey: server.PublicKey().String()},
			{ID: "lan-id", Name: "lan", Purpose: "corporate", Enabled: true,
				IPSubnet: "10.2.0.1/16", IPv6Subnet: "fd2c:f4cb:63be:2::1/64", IPv6InterfaceType: "static"},
			{ID: "retro-id", Name: "retro", Purpose: "corporate", Enabled: true,
				IPSubnet: "10.51.0.1/16", IPv6Subnet: "fd2c:f4cb:63be:33::1/64", IPv6InterfaceType: "none"},
			{ID: "mgmt-id", Name: "mgmt", Purpose: "corporate", Enabled: false, IPSubnet: "10.1.0.1/16"},
		},
		NextID: 100,
	}
}

func (f *Console) Networks(context.Context) ([]unifi.Network, error) {
	return slices.Clone(f.Nets), nil
}

func (f *Console) Peers(_ context.Context, networkID string) ([]unifi.Peer, error) {
	var out []unifi.Peer
	for _, p := range f.List {
		if p.NetworkID == networkID {
			out = append(out, p)
		}
	}
	return out, nil
}

// conflict mimics the console refusing duplicate keys and addresses.
func (f *Console) conflict(p unifi.Peer) error {
	for _, r := range f.List {
		if r.ID == p.ID || r.NetworkID != p.NetworkID {
			continue
		}
		if r.PublicKey == p.PublicKey {
			return errors.New("PublicKeyAlreadyExists")
		}
		if r.InterfaceIP == p.InterfaceIP {
			return errors.New("UserIpAlreadyInUse")
		}
	}
	return nil
}

func (f *Console) AddPeer(_ context.Context, networkID string, p unifi.Peer) error {
	p.NetworkID = networkID
	if p.ID != "" {
		return errors.New("add with an id")
	}
	if err := f.conflict(p); err != nil {
		return err
	}
	p.ID = fmt.Sprintf("peer-%d", f.NextID)
	f.NextID++
	f.List = append(f.List, p)
	f.Ops = append(f.Ops, "add")
	return nil
}

func (f *Console) find(id string) int {
	return slices.IndexFunc(f.List, func(r unifi.Peer) bool { return r.ID == id })
}

func (f *Console) UpdatePeer(_ context.Context, networkID string, p unifi.Peer) error {
	p.NetworkID = networkID
	i := f.find(p.ID)
	if i < 0 {
		return fmt.Errorf("no such peer %s", p.ID)
	}
	if err := f.conflict(p); err != nil {
		return err
	}
	f.List[i] = p
	f.Ops = append(f.Ops, "update")
	return nil
}

func (f *Console) RemovePeer(_ context.Context, _ string, id string) error {
	i := f.find(id)
	if i < 0 {
		return fmt.Errorf("no such peer %s", id)
	}
	f.List = slices.Delete(f.List, i, i+1)
	f.Ops = append(f.Ops, "remove")
	return nil
}

// AddPeerDirect adds a peer as an admin would in the UniFi UI.
func (f *Console) AddPeerDirect(name, key, ip, ip6 string) {
	f.List = append(f.List, unifi.Peer{
		ID: fmt.Sprintf("peer-%d", f.NextID), NetworkID: ServerID, Name: name,
		PublicKey: key, InterfaceIP: ip, InterfaceIPv6: ip6, AllowedIPs: []string{},
	})
	f.NextID++
}
