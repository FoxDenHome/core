package logins

import (
	"fmt"
	"net"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

func unit(slot int) string { return fmt.Sprintf("foxcompute-claim-%d", slot) }

type systemd struct{ cfg Config }

func (s systemd) ids(slot int) (uid, gid int, err error) {
	u, err := user.Lookup(fmt.Sprint(s.cfg.User, slot))
	if err != nil {
		return 0, 0, err
	}
	if uid, err = strconv.Atoi(u.Uid); err != nil {
		return 0, 0, err
	}
	gid, err = strconv.Atoi(u.Gid)
	return uid, gid, err
}

func (s systemd) running(slot int) bool {
	return exec.Command("systemctl", "is-active", "--quiet", unit(slot)+".service").Run() == nil
}

// stop returns once no process of the unit is left.
func (s systemd) stop(slot int) error {
	name := unit(slot) + ".service"
	out, err := exec.Command("systemctl", "show", "--property=LoadState", "--value", name).Output()
	if err != nil {
		return fmt.Errorf("looking for %s: %w", name, err)
	}
	if strings.TrimSpace(string(out)) == "not-found" {
		return nil
	}
	return command("systemctl", "stop", name)
}

func (s systemd) start(slot int, o report.Order) error {
	name := fmt.Sprint(s.cfg.User, slot)
	dir := filepath.Join(s.cfg.Dir, fmt.Sprint(slot))
	args := []string{
		"--quiet", "--collect", "--service-type=exec",
		"--unit=" + unit(slot), "--slice=foxcompute.slice", "--uid=" + name, "--gid=" + name,
		"--description=Claim " + o.Claim + " of an agent",
		"--working-directory=" + dir + "/home",
	}
	for _, p := range append([]string{
		fmt.Sprintf("CPUQuota=%d%%", o.Threads*100),
		fmt.Sprintf("MemoryMax=%dM", o.MemoryMB),
		"TasksMax=32768",
		"LimitNOFILE=524288",
		// Behind everything else, along with the slice's weights
		"Nice=19",
		"IOSchedulingClass=idle",
		"OOMScoreAdjust=1000",
		"OOMPolicy=continue", // not the whole claim

		// All of it goes at the end
		"KillMode=control-group",
		"TimeoutStopSec=10",
		// Containers can have cgroups of their own in there
		"Delegate=yes",
		// Without these it could start something outside of the unit, or leave files
		"InaccessiblePaths=-/run/dbus -/run/systemd/private",
		"ProtectSystem=strict",
		"ReadWritePaths=" + dir + "/home",
		"BindPaths=" + dir + "/tmp:/tmp " + dir + "/tmp:/var/tmp",
		"TemporaryFileSystem=/dev/shm:mode=1777",
		"RemoveIPC=yes",
		"RuntimeDirectory=" + unit(slot),
		"RuntimeDirectoryMode=0700",
		"ProtectHome=yes",
	}, s.groups(o)...) {
		args = append(args, "--property="+p)
	}
	args = append(args, "--", s.cfg.SSHD, "-D", "-e", "-f", filepath.Join(s.cfg.RunDir, fmt.Sprint(slot), "sshd_config"))
	if err := command("systemd-run", args...); err != nil {
		return err
	}
	var err error
	for range 50 {
		var c net.Conn
		if c, err = net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", s.cfg.Port+slot), time.Second); err == nil {
			return c.Close()
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("the SSH server doesn't answer: %w", err)
}

func (s systemd) hostKey(file string) error {
	return command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", file)
}

func (s systemd) groups(o report.Order) []string {
	if !o.GPU || len(s.cfg.GPUGroups) == 0 {
		return nil
	}
	return []string{"SupplementaryGroups=" + strings.Join(s.cfg.GPUGroups, " ")}
}
