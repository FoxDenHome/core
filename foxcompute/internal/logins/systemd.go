package logins

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

func unit(slot int) string    { return fmt.Sprintf("foxcompute-claim-%d", slot) }
func netUnit(slot int) string { return fmt.Sprintf("foxcompute-net-%d", slot) }
func sshUnit(slot int) string { return fmt.Sprintf("foxcompute-ssh-%d", slot) }

type systemd struct{ cfg Config }

func (s systemd) ids(slot int) (uid, gid int, err error) { return lookup(fmt.Sprint(s.cfg.User, slot)) }

// enforce has nothing to do, as the kernel does it.
func (s systemd) enforce(map[int]report.Order, int) {}

func (s systemd) environment(slot int) string { return "XDG_RUNTIME_DIR=/run/" + unit(slot) }

func (s systemd) allowed() error { return nil }

func (s systemd) slotDir(slot int) string { return filepath.Join(s.cfg.Dir, fmt.Sprint(slot)) }

func (s systemd) home(slot int) string { return filepath.Join(s.slotDir(slot), "home") }

func (s systemd) makeHome(slot, uid, gid int) error { return makeDirs(s.slotDir(slot), uid, gid) }

func (s systemd) deleteHome(slot int) error { return removeDirs(s.slotDir(slot)) }

// running doesn't take no answer for a no, which would end a claim that runs: systemd may be
// busy with itself, or systemctl was killed along with us, as we are being restarted.
func (s systemd) running(slot int) (bool, error) {
	name := unit(slot) + ".service"
	state, err := show(name, "ActiveState")
	if err != nil {
		return false, err
	}
	switch state {
	case "active", "reloading":
		return true, nil
	case "":
		return false, fmt.Errorf("systemd doesn't say whether %s runs", name)
	default:
		return false, nil
	}
}

// stop returns once no process of the claim is left.
func (s systemd) stop(slot int) error {
	for _, name := range []string{sshUnit(slot) + ".socket", sshUnit(slot) + ".service", netUnit(slot) + ".service", unit(slot) + ".service"} {
		if err := stopUnit(name); err != nil {
			return err
		}
	}
	return disconnect(slot)
}

// show is a property of a unit.
func show(name, property string) (string, error) {
	out, err := exec.Command("systemctl", "show", "--property="+property, "--value", name).Output()
	if err != nil {
		return "", fmt.Errorf("asking systemd about %s: %w", name, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func stopUnit(name string) error {
	state, err := show(name, "LoadState")
	if err != nil {
		return err
	}
	if state == "not-found" {
		return nil
	}
	return command("systemctl", "stop", name)
}

// limits are how far a claim can go beyond what it requested.
func limits(o report.Order) []string {
	return []string{
		// While the CPU has nothing else to do. When claims compete, each gets a share
		// by what it requested.
		fmt.Sprintf("CPUQuota=%d%%", o.CPULimitPercent),
		fmt.Sprintf("CPUWeight=%d", min(o.Threads*10, 10000)),
		// The hub says how much there is to spare. No MemoryHigh, which makes what goes
		// beyond it crawl instead of fail, and no swap, which would get around the limit
		// (and keep systemd busy when the limit is lowered).
		fmt.Sprintf("MemoryMax=%dM", o.MemoryLimitMB),
		"MemorySwapMax=0",
	}
}

// limit's settings go away with the unit, as that is a transient one.
func (s systemd) limit(slot int, o report.Order) error {
	return command("systemctl", append([]string{"set-property", "--runtime", unit(slot) + ".service"}, limits(o)...)...)
}

// limitAll is for what the limits of the claims add up to beyond what they can have.
func (s systemd) limitAll(memoryMB int) error {
	return command("systemctl", "set-property", "--runtime", "foxcompute.slice", fmt.Sprintf("MemoryMax=%dM", memoryMB))
}

func (s systemd) start(slot int, o report.Order) error {
	if o.Untrusted && (s.cfg.Pasta == "" || s.cfg.SocketProxy == "") {
		return errors.New("untrusted claims aren't set up on this machine")
	}
	if o.Untrusted {
		if err := s.network(slot); err != nil {
			return err
		}
	}
	name := fmt.Sprint(s.cfg.User, slot)
	dir := filepath.Join(s.cfg.Dir, fmt.Sprint(slot))
	args := []string{
		"--quiet", "--collect", "--service-type=exec",
		"--unit=" + unit(slot), "--slice=foxcompute.slice", "--uid=" + name, "--gid=" + name,
		"--description=Claim " + o.Claim + " of an agent",
		"--working-directory=" + dir + "/home",
	}
	for _, p := range slices.Concat(limits(o), []string{
		"TasksMax=32768",
		"LimitNOFILE=524288",
		// Behind everything else, along with the slice's weights
		"Nice=19",
		"IOSchedulingClass=idle",
		fmt.Sprintf("OOMScoreAdjust=%d", o.OOMScoreAdjust),
		"OOMPolicy=continue", // not the whole claim

		// All of it goes at the end
		"KillMode=control-group",
		"TimeoutStopSec=10",
		// Containers can have cgroups of their own in there
		"Delegate=yes",
		// Without these it could start something outside of the unit, or leave files
		"InaccessiblePaths=" + hostSockets,
		"ProtectSystem=strict",
		"ReadWritePaths=" + dir + "/home",
		"BindPaths=" + dir + "/tmp:/tmp " + dir + "/tmp:/var/tmp",
		"TemporaryFileSystem=/dev/shm:mode=1777",
		"RemoveIPC=yes",
		"RuntimeDirectory=" + unit(slot),
		"RuntimeDirectoryMode=0700",
		"ProtectHome=yes",
		// Not ProtectKernelTunables and the like, which put mounts over parts of /proc: the
		// kernel then refuses containers a /proc of their own. Nor NoNewPrivileges, which
		// breaks newuidmap, and so rootless containers.
	}, noSecrets(secretDirs), s.gpu(o), s.cfg.Properties, s.untrusted(slot, o)) {
		args = append(args, "--property="+p)
	}
	args = append(args, "--", s.cfg.SSHD, "-D", "-e", "-f", filepath.Join(s.cfg.RunDir, fmt.Sprint(slot), "sshd_config"))
	if err := command("systemd-run", args...); err != nil {
		return err
	}
	if o.Untrusted {
		if err := s.proxy(slot); err != nil {
			return err
		}
	}
	return answers(s.cfg.Port + slot)
}

// hostSockets are where the host's services listen for requests of any user. What a
// claim needs of them isn't here: name lookups (nscd, userdb, resolve) and the Nix daemon.
const hostSockets = "-/run/dbus -/run/systemd/private -/run/systemd/machine" +
	" -/run/systemd/io.systemd.Manager -/run/systemd/io.systemd.Login -/run/systemd/io.systemd.Import" +
	" -/run/systemd/io.systemd.Hostname -/run/systemd/io.systemd.Credentials -/run/systemd/io.systemd.AskPassword" +
	" -/run/systemd/io.systemd.FactoryReset -/run/systemd/io.systemd.ManagedOOM" +
	" -/run/docker.sock -/run/containerd -/run/podman -/run/libvirt -/run/cups -/run/avahi-daemon -/run/pcscd -/run/udisks2" +
	" -/run/rpcbind.sock -/run/credentials"

// secretDirs have the secrets of the host's services (sops-nix).
var secretDirs = []string{"/run/secrets", "/run/secrets.d"}

// noSecrets has the claim see empty directories there. InaccessiblePaths would do, but
// our nix.conf ends in an !include of a secret. That may be missing, but if Nix isn't
// allowed to look, it ignores all of nix.conf without a word: no flakes, and no caches.
func noSecrets(dirs []string) []string {
	var out []string
	for _, dir := range dirs {
		// Not links, which lead into the other one. systemd would make what doesn't exist.
		if info, err := os.Lstat(dir); err == nil && info.IsDir() {
			out = append(out, "TemporaryFileSystem="+dir+":mode=0755,ro")
		}
	}
	return out
}

// greeted says whether an SSH server answers. A connection isn't enough, as the proxy of
// untrusted claims takes any.
func greeted(addr string) error {
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return err
	}
	defer c.Close() //nolint:errcheck
	if err := c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	b := make([]byte, 4)
	if _, err := io.ReadFull(c, b); err != nil {
		return err
	}
	if string(b) != "SSH-" {
		return fmt.Errorf("something else is on %s", addr)
	}
	return nil
}

func (s systemd) hostKey(file string) error { return generateKey(file) }

// Devices a claim can use without asking for a GPU, besides null, ptys and the like.
var devices = []string{"/dev/kvm", "/dev/fuse", "/dev/net/tun", "/dev/vhost-net", "/dev/vhost-vsock"}

// gpuDevices are hidden from claims without a GPU. What keeps them from using one is
// that it isn't in devices, so it doesn't matter if this misses any.
func gpuDevices() string {
	paths := []string{"-/dev/dri", "-/dev/kfd", "-/dev/nvidiactl", "-/dev/nvidia-modeset", "-/dev/nvidia-uvm", "-/dev/nvidia-uvm-tools", "-/dev/nvidia-caps"}
	for n := range 16 {
		paths = append(paths, fmt.Sprintf("-/dev/nvidia%d", n))
	}
	return strings.Join(paths, " ")
}

// nvidiaEGL is what makes libglvnd load NVIDIA's EGL library, which crashes programs like
// Xvfb if it can't open the devices. Without it, they get Mesa's, which renders in software.
const nvidiaEGL = "-/usr/share/glvnd/egl_vendor.d/10_nvidia.json -/etc/glvnd/egl_vendor.d/10_nvidia.json" +
	" -/run/opengl-driver/share/glvnd/egl_vendor.d/10_nvidia.json -/run/opengl-driver-32/share/glvnd/egl_vendor.d/10_nvidia.json"

// gpuDrivers are the names in /proc/devices of what a claim with a GPU can use.
var gpuDrivers = []string{"char-drm", "char-kfd", "char-nvidia*"}

// gpu gives a claim that asked for it all GPUs, and keeps the others from them: their
// devices are often open to all users.
func (s systemd) gpu(o report.Order) []string {
	out := []string{"DevicePolicy=closed"}
	for _, d := range devices {
		out = append(out, "DeviceAllow="+d+" rw")
	}
	if !o.GPU {
		return append(out, "InaccessiblePaths="+gpuDevices()+" "+nvidiaEGL)
	}
	for _, d := range gpuDrivers {
		out = append(out, "DeviceAllow="+d+" rw")
	}
	if len(s.cfg.GPUGroups) > 0 {
		out = append(out, "SupplementaryGroups="+strings.Join(s.cfg.GPUGroups, " "))
	}
	return out
}
