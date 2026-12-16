// Package mdns browses DNS-SD services on the machine's LAN interfaces,
// skipping loopback, tunnels, VPNs, container bridges and Bluetooth PAN, where
// no receiver is found and some of which reject multicast.
package mdns

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/grandcat/zeroconf"
)

// Browse calls found for each instance of service on the LAN interfaces
// until ctx is done. found runs on one goroutine, and not after Browse
// returns.
func Browse(ctx context.Context, service string, found func(*zeroconf.ServiceEntry)) error {
	ifaces, traffic, err := lanInterfaces()
	if err != nil {
		return fmt.Errorf("mDNS interfaces: %w", err)
	}
	if len(ifaces) == 0 {
		return nil
	}

	resolver, err := zeroconf.NewResolver(
		zeroconf.SelectIfaces(ifaces),
		zeroconf.SelectIPTraffic(traffic),
	)
	if err != nil {
		return fmt.Errorf("zeroconf resolver: %w", err)
	}

	entries := make(chan *zeroconf.ServiceEntry, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for entry := range entries {
			found(entry)
		}
	}()

	if err := resolver.Browse(ctx, service, "local.", entries); err != nil {
		return fmt.Errorf("browse: %w", err)
	}

	<-ctx.Done()
	<-done
	return nil
}

func lanInterfaces() ([]net.Interface, zeroconf.IPType, error) {
	systemIfaces, err := net.Interfaces()
	if err != nil {
		return nil, 0, err
	}

	ifaces := make([]net.Interface, 0, len(systemIfaces))
	var traffic zeroconf.IPType
	for _, iface := range systemIfaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		hasIPv4, hasIPv6 := addressFamilies(addrs)
		if !isLANInterface(iface, hasIPv4, hasIPv6) {
			continue
		}

		ifaces = append(ifaces, iface)
		if hasIPv4 {
			traffic |= zeroconf.IPv4
		}
		if hasIPv6 {
			traffic |= zeroconf.IPv6
		}
	}

	return ifaces, traffic, nil
}

func isLANInterface(iface net.Interface, hasIPv4, hasIPv6 bool) bool {
	if iface.Flags&net.FlagUp == 0 {
		return false
	}
	if iface.Flags&net.FlagMulticast == 0 {
		return false
	}
	if iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
		return false
	}
	if isNonLANInterfaceName(iface.Name) {
		return false
	}
	return hasIPv4 || hasIPv6
}

func isNonLANInterfaceName(name string) bool {
	name = strings.ToLower(name)
	prefixes := [...]string{
		"bnep", "bluetooth", "bt", "pan",
		"br-", "cilium", "cni", "docker", "flannel", "kube", "podman", "veth", "virbr",
		"tailscale", "tap", "tun", "utun", "wg", "zt",
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func addressFamilies(addrs []net.Addr) (hasIPv4, hasIPv6 bool) {
	for _, addr := range addrs {
		ip := ipFromAddr(addr)
		if ip == nil || !isUsableAddress(ip) {
			continue
		}
		if ip.To4() != nil {
			hasIPv4 = true
		} else {
			hasIPv6 = true
		}
	}
	return hasIPv4, hasIPv6
}

func ipFromAddr(addr net.Addr) net.IP {
	switch addr := addr.(type) {
	case *net.IPNet:
		return addr.IP
	case *net.IPAddr:
		return addr.IP
	default:
		return nil
	}
}

func isUsableAddress(ip net.IP) bool {
	return ip != nil &&
		!ip.IsUnspecified() &&
		!ip.IsLoopback() &&
		!ip.IsLinkLocalUnicast() &&
		!ip.IsMulticast()
}

// ParseTXT splits DNS-SD TXT records into key/value pairs.
func ParseTXT(records []string) map[string]string {
	m := make(map[string]string, len(records))
	for _, r := range records {
		k, v, _ := strings.Cut(r, "=")
		m[k] = v
	}
	return m
}

// UnescapeName removes DNS-SD backslash escapes from an mDNS instance name.
// e.g. "Living\ Room\ \(2\)" -> "Living Room (2)"
func UnescapeName(s string) string {
	buf := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			if i+3 < len(s) && isASCIIDigit(s[i+1]) && isASCIIDigit(s[i+2]) && isASCIIDigit(s[i+3]) {
				v, err := strconv.Atoi(s[i+1 : i+4])
				if err == nil && v >= 0 && v <= 255 {
					buf = append(buf, byte(v))
					i += 3
					continue
				}
			}

			i++
		} else {
			buf = append(buf, s[i])
			continue
		}

		buf = append(buf, s[i])
	}
	return string(buf)
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}
