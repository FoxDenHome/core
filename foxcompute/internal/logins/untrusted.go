package logins

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

// Untrusted claims have a network namespace of their own. Two units next to the
// claim's connect it:
//
//   - pasta carries its connections out as sockets of its own, in the host's network.
//     They are all in pasta's unit, where systemd's IP filter drops what isn't for the
//     internet. The claim can't change that, whatever it does in its namespace.
//   - systemd-socket-proxyd brings SSH in. It runs in the claim's namespace with a
//     listening socket of the host's.

// blocked is what isn't the internet. The host's own addresses come on top, which
// may be public.
var blocked = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4",
	"::/0", // pasta only does IPv4
}

// Public ones, as the host's own are in the LAN or on its localhost.
const untrustedResolvers = "nameserver 1.1.1.1\nnameserver 9.9.9.9\n"

// untrustedNix is for a store in the home. The daemon isn't there for untrusted claims,
// as it lets fixed-output builds use the host's network. The host's caches may be in the LAN.
func untrustedNix(home string) string {
	return "store = " + home + "/.nix-store\nsubstituters = https://cache.nixos.org\n"
}

// untrusted are the properties that only untrusted claims have.
func (s systemd) untrusted(slot int, o report.Order) []string {
	if !o.Untrusted {
		return nil
	}
	run := filepath.Join(s.cfg.RunDir, fmt.Sprint(slot))
	return []string{
		"NetworkNamespacePath=" + netnsPath(slot),
		// Sockets of the host's services are a way to its network, too, so of /run it
		// only has what it needs
		"TemporaryFileSystem=/run:mode=0755",
		"BindReadOnlyPaths=" + run + " -/run/current-system -/run/opengl-driver -/run/opengl-driver-32",
		"BindPaths=/run/" + unit(slot),
		"BindReadOnlyPaths=" + run + "/resolv.conf:/etc/resolv.conf",
		"InaccessiblePaths=-/nix/var/nix/daemon-socket",
		// Not part of network namespaces: it leads to the host and its VMs
		"RestrictAddressFamilies=~AF_VSOCK",
	}
}

// network makes the network of a claim before it starts.
func (s systemd) network(slot int) error {
	deny := blocked
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return fmt.Errorf("the host's addresses: %w", err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			deny = append(deny[:len(deny):len(deny)], n.IP.String())
		}
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// Not PrivateNetwork, as pasta has no rights to /proc/PID/ns of the claim
	if err := ip("netns", "add", netns(slot)); err != nil {
		return err
	}
	if err := ip("-netns", netns(slot), "link", "set", "lo", "up"); err != nil {
		return err
	}
	// It forks once the network is there
	return command("systemd-run", "--quiet", "--collect", "--service-type=forking",
		"--unit="+netUnit(slot), "--slice=foxcompute.slice", "--description=Network of an untrusted claim",
		"--property=IPAddressDeny="+strings.Join(deny, " "),
		// systemd only warns if the kernel can't filter
		"--property=ExecStartPre="+self+" -check-blocked",
		"--property=MemoryMax=512M", "--property=MemorySwapMax=0",
		// To join the network; pasta gives them up after. As root it does before.
		"--property=DynamicUser=yes", "--property=AmbientCapabilities=CAP_SYS_ADMIN CAP_NET_ADMIN",
		"--property=CapabilityBoundingSet=CAP_SYS_ADMIN CAP_NET_ADMIN",
		"--property=ProtectHome=yes", "--property=ProtectProc=invisible",
		"--property=InaccessiblePaths="+hostSockets+" -"+strings.Join(secretDirs, " -"),
		"--", s.cfg.Pasta, "--quiet", "--ipv4-only", "--config-net",
		"--address", "10.0.2.15", "--netmask", "24", "--gateway", "10.0.2.2",
		"--no-map-gw", "--tcp-ports", "none", "--udp-ports", "none", "--tcp-ns", "none", "--udp-ns", "none",
		"--netns", netnsPath(slot))
}

// proxy lets SSH into the claim's network.
func (s systemd) proxy(slot int) error {
	return command("systemd-run", "--quiet", "--collect", "--service-type=notify",
		"--unit="+sshUnit(slot), "--slice=foxcompute.slice", "--description=SSH to an untrusted claim",
		fmt.Sprintf("--socket-property=ListenStream=%d", s.cfg.Port+slot),
		"--property=NetworkNamespacePath="+netnsPath(slot),
		"--property=DynamicUser=yes", "--property=CapabilityBoundingSet=", "--property=ProtectProc=invisible",
		"--", s.cfg.SocketProxy, fmt.Sprintf("127.0.0.1:%d", s.cfg.Port+slot))
}

func netns(slot int) string     { return fmt.Sprintf("foxcompute-%d", slot) }
func netnsPath(slot int) string { return "/run/netns/" + netns(slot) }

// ip runs outside of our unit, which has neither the rights nor the host's mounts.
func ip(args ...string) error {
	program, err := exec.LookPath("ip")
	if err != nil {
		return err
	}
	return command("systemd-run", append([]string{"--quiet", "--collect", "--wait", "--service-type=oneshot", "--", program}, args...)...)
}

// disconnect removes what is left of the network once its units are stopped.
func disconnect(slot int) error {
	if _, err := os.Lstat(netnsPath(slot)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return ip("netns", "delete", netns(slot))
}

// CheckBlocked fails if the IP filter of the unit it runs in doesn't work.
func CheckBlocked() error {
	c, err := net.DialTimeout("udp", "127.0.0.1:9", time.Second)
	if err != nil {
		return nil //nolint:nilerr // blocked
	}
	defer c.Close() //nolint:errcheck
	if _, err := c.Write([]byte("x")); err == nil {
		return errors.New("the host's localhost can be reached: no IPAddressDeny here?")
	}
	return nil
}
