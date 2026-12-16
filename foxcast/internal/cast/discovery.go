package cast

import (
	"context"
	"net"
	"strconv"

	"github.com/grandcat/zeroconf"

	"github.com/FoxDenHome/core/foxcast/internal/mdns"
)

// serviceType is the DNS-SD service Cast devices and groups advertise.
const serviceType = "_googlecast._tcp"

// DefaultPort is the Cast channel port of a single device. Groups (and
// devices hosting more than one receiver) use other ports, from mDNS.
const DefaultPort = 8009

// Capability bits of the ca TXT key (Chromium's CastDeviceCapability).
const (
	CapabilityVideoOut       uint64 = 1 << 0
	CapabilityVideoIn        uint64 = 1 << 1
	CapabilityAudioOut       uint64 = 1 << 2
	CapabilityAudioIn        uint64 = 1 << 3
	CapabilityDevMode        uint64 = 1 << 4
	CapabilityMultizoneGroup uint64 = 1 << 5
)

// Device is a Cast device or speaker group found by mDNS.
type Device struct {
	// Name is the friendly name (fn), e.g. "Living Room TV".
	Name string
	// Model is the model name (md), e.g. "Chromecast", "Google Cast Group".
	Model string
	// ID is the device's UUID (id), without dashes.
	ID   string
	IP   string
	Port int
	// Capabilities is the ca bit mask (Capability*).
	Capabilities uint64
	// StatusText is what the device is showing (rs), e.g. "YouTube"; empty
	// when idle.
	StatusText string
}

// Addr is the device's Cast channel address ("host:port").
func (d Device) Addr() string {
	return net.JoinHostPort(d.IP, strconv.Itoa(d.Port))
}

// HasVideo reports whether the device has a screen.
func (d Device) HasVideo() bool { return d.Capabilities&CapabilityVideoOut != 0 }

// IsGroup reports whether d is a speaker group rather than one device.
func (d Device) IsGroup() bool { return d.Capabilities&CapabilityMultizoneGroup != 0 }

// Discover browses for Cast devices until ctx is done.
func Discover(ctx context.Context) ([]Device, error) {
	var devices []Device
	err := mdns.Browse(ctx, serviceType, func(entry *zeroconf.ServiceEntry) {
		if d, ok := parseServiceEntry(entry); ok {
			devices = append(devices, d)
		}
	})
	return devices, err
}

func parseServiceEntry(entry *zeroconf.ServiceEntry) (Device, bool) {
	var ip string
	switch {
	case len(entry.AddrIPv4) > 0:
		ip = entry.AddrIPv4[0].String()
	case len(entry.AddrIPv6) > 0:
		ip = entry.AddrIPv6[0].String()
	default:
		return Device{}, false
	}
	txt := mdns.ParseTXT(entry.Text)
	d := Device{
		Name:       txt["fn"],
		Model:      txt["md"],
		ID:         txt["id"],
		IP:         ip,
		Port:       entry.Port,
		StatusText: txt["rs"],
	}
	if d.Name == "" {
		d.Name = mdns.UnescapeName(entry.Instance)
	}
	if d.Port == 0 {
		d.Port = DefaultPort
	}
	d.Capabilities, _ = strconv.ParseUint(txt["ca"], 10, 64)
	return d, true
}
