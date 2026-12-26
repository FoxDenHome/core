package logins

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/mactop"
	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

// launchd is for macOS, which has neither cgroups nor namespaces. What a claim starts is known
// by its user, which runs nothing else, so what ends with a claim is all that the user has:
// processes, jobs of launchd, and files in the directories every user can write to. What it
// can't see is up to the permissions of files.
//
// The limits are weaker than systemd's: memory is only looked at every few seconds, and
// CPU time isn't limited at all, but the claims' processes have a low priority.
type launchd struct {
	cfg     Config
	checked time.Time
	awake   *exec.Cmd
}

const (
	checkEvery = 5 * time.Second
	// kill -1 as the user gets all that it runs, so it must never be a person's or the system's
	firstUID = 60000
)

func label(slot int) string { return fmt.Sprintf("network.foxden.foxcompute-claim-%d", slot) }

func (l *launchd) ids(slot int) (uid, gid int, err error) {
	uid, gid, err = lookup(fmt.Sprint(l.cfg.User, slot))
	if err == nil && (uid < firstUID || gid < firstUID) {
		err = fmt.Errorf("%s%d has the UID %d and GID %d, which can't be a claim's", l.cfg.User, slot, uid, gid)
	}
	return uid, gid, err
}

func (l *launchd) environment(slot int) string {
	// sshd passes on no locale, and much of what builds for Apple's systems wants UTF-8
	return "TMPDIR=" + filepath.Join(l.cfg.Dir, fmt.Sprint(slot), "tmp") + " LANG=en_US.UTF-8"
}

func (l *launchd) hostKey(file string) error { return generateKey(file) }

func (l *launchd) running(slot int) (bool, error) {
	uid, _, err := l.ids(slot)
	if err != nil {
		return false, err
	}
	out, err := exec.Command("/bin/launchctl", "print", fmt.Sprintf("user/%d/%s", uid, label(slot))).CombinedOutput()
	return jobRuns(string(out), err)
}

// jobRuns only takes a clear no for a no, as that ends the claim's processes.
func jobRuns(out string, err error) (bool, error) {
	if err != nil {
		if strings.Contains(out, "Could not find") {
			return false, nil
		}
		return false, fmt.Errorf("asking launchd: %w: %s", err, strings.TrimSpace(out))
	}
	for line := range strings.Lines(out) {
		if state, ok := strings.CutPrefix(strings.TrimSpace(line), "state = "); ok {
			return state == "running", nil // the first is the job's own
		}
	}
	return false, errors.New("launchd doesn't say whether the login runs")
}

// stop returns once the user has no process left.
func (l *launchd) stop(slot int) error {
	uid, gid, err := l.ids(slot)
	if err != nil {
		return err
	}
	// With the user's domain go all jobs in it, also those the claim made. It fails if there is
	// none, or it takes a while; what counts is what is left
	domainErr := command("/bin/launchctl", "bootout", fmt.Sprintf("user/%d", uid))
	var left []string
	for range 75 {
		if left, err = processes(uid); err != nil {
			return err
		}
		if len(left) == 0 {
			return errors.Join(l.unmount(slot), l.cleanShared(uid))
		}
		// All of the user's at once, so that none can start another in between. As the user, so
		// that it can't hit anyone else's
		kill := exec.Command("/bin/kill", "-9", "-1")
		kill.Dir = "/"
		kill.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}} //nolint:gosec // checked by ids
		_ = kill.Run()                                                                                               // it may get itself, too
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("processes of %s%d don't end: %s (launchctl: %v)", l.cfg.User, slot, strings.Join(left, ", "), domainErr)
}

// processes are those of a user, also if they are setuid, as "PID name".
func processes(uid int) ([]string, error) {
	out, err := exec.Command("/bin/ps", "-Axo", "pid=,uid=,ruid=,stat=,comm=").Output()
	if err != nil {
		return nil, fmt.Errorf("listing the processes: %w", err)
	}
	return processesOf(uid, string(out)), nil
}

func processesOf(uid int, ps string) []string {
	var left []string
	id := strconv.Itoa(uid)
	for line := range strings.Lines(ps) {
		f := strings.Fields(line)
		if len(f) >= 5 && (f[1] == id || f[2] == id) && !strings.HasPrefix(f[3], "Z") {
			left = append(left, f[0]+" "+strings.Join(f[4:], " "))
		}
	}
	return left
}

// unmount detaches disk images, which stay when whoever attached them is gone.
func (l *launchd) unmount(slot int) error {
	out, err := exec.Command("/sbin/mount").Output()
	if err != nil {
		return fmt.Errorf("listing what is mounted: %w", err)
	}
	var errs []error
	for _, path := range mountsOf(fmt.Sprint(l.cfg.User, slot), string(out)) {
		if command("/usr/bin/hdiutil", "detach", "-force", path) != nil { // not an image
			errs = append(errs, command("/sbin/umount", "-f", path))
		}
	}
	return errors.Join(errs...)
}

func mountsOf(user, mount string) []string {
	var paths []string
	for line := range strings.Lines(mount) {
		line, ok := strings.CutSuffix(strings.TrimSpace(line), ", mounted by "+user+")")
		_, rest, ok2 := strings.Cut(line, " on ")
		if end := strings.LastIndex(rest, " ("); ok && ok2 && end > 0 {
			paths = append(paths, rest[:end])
		}
	}
	slices.Reverse(paths) // what is mounted in another one first
	return paths
}

// Where every user can leave files. TMPDIR isn't there, but not everything looks at that.
var shared = []string{"/private/tmp", "/private/var/tmp", "/Users/Shared", "/Library/Caches"}

func (l *launchd) cleanShared(uid int) error {
	var errs []error
	for _, dir := range shared {
		errs = append(errs, l.removeOwned(dir, uid))
	}
	// The user's own directories for caches and temporary files, which stay as such: macOS only
	// makes them once
	dirs, _ := filepath.Glob("/private/var/folders/*/*") // the pattern is fine
	for _, dir := range dirs {
		if owner(dir) == uid {
			errs = append(errs, l.removeOwned(dir, uid))
			for _, sub := range []string{"0", "C", "T"} {
				if sub = filepath.Join(dir, sub); owner(sub) == uid {
					errs = append(errs, l.removeOwned(sub, uid))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// removeOwned deletes what a user has in a directory, besides the subdirectories macOS made.
func (l *launchd) removeOwned(dir string, uid int) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if owner(path) != uid || (strings.HasPrefix(dir, "/private/var/folders/") && slices.Contains([]string{"0", "C", "T", "X"}, e.Name())) {
			continue
		}
		errs = append(errs, l.remove(path))
	}
	return errors.Join(errs...)
}

// owner is -1 if there's nothing. It doesn't follow symlinks.
func owner(path string) int {
	info, err := os.Lstat(path)
	if err != nil {
		return -1
	}
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(s.Uid)
	}
	return -1
}

// remove also gets rid of files that their owner made immutable, which holds for root, too.
func (l *launchd) remove(path string) error {
	if os.RemoveAll(path) == nil {
		return nil
	}
	_ = command("/usr/bin/chflags", "-R", "-P", "nouchg,nouappnd", path) // what it can't do shows below
	_ = command("/bin/chmod", "-R", "-P", "-N", path)
	return os.RemoveAll(path)
}

// limit has nothing to do: enforce goes by the orders.
func (l *launchd) limit(int, report.Order) error { return nil }
func (l *launchd) limitAll(int) error            { return nil }

func (l *launchd) start(slot int, o report.Order) error {
	if o.Untrusted {
		return errors.New("there are no untrusted claims on macOS")
	}
	uid, gid, err := l.ids(slot)
	if err != nil {
		return err
	}
	run := filepath.Join(l.cfg.RunDir, fmt.Sprint(slot))
	log := filepath.Join(run, "sshd.log")
	if err := errors.Join(os.WriteFile(log, nil, 0o600), os.Chown(log, uid, gid)); err != nil {
		return err
	}
	file := filepath.Join(run, "claim.plist")
	if err := writeFile(file, []byte(l.job(slot, log)), 0o644, 0); err != nil {
		return err
	}
	domain := fmt.Sprintf("user/%d", uid)
	// An earlier claim could have disabled it, which launchd remembers
	_ = command("/bin/launchctl", "enable", domain+"/"+label(slot))
	for range 10 { // the domain of the last claim may still be going away
		if err = command("/bin/launchctl", "bootstrap", domain, file); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	return answers(l.cfg.Port + slot)
}

// job is the property list of the claim's SSH server.
func (l *launchd) job(slot int, log string) string {
	text := func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s)) // a Builder takes everything
		return "<string>" + b.String() + "</string>"
	}
	args := ""
	for _, a := range []string{l.cfg.SSHD, "-D", "-e", "-f", filepath.Join(l.cfg.RunDir, fmt.Sprint(slot), "sshd_config")} {
		args += text(a)
	}
	const files = "<dict><key>NumberOfFiles</key><integer>65536</integer></dict>"
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>` + text(label(slot)) + `
	<key>ProgramArguments</key><array>` + args + `</array>
	<key>WorkingDirectory</key>` + text(filepath.Join(l.cfg.Dir, fmt.Sprint(slot), "home")) + `
	<key>StandardErrorPath</key>` + text(log) + `
	<key>RunAtLoad</key><true/>
	<key>LimitLoadToSessionType</key><string>Background</string>
	<!-- Not Background, which would keep it on the efficiency cores -->
	<key>ProcessType</key><string>Interactive</string>
	<key>Nice</key><integer>10</integer>
	<key>SoftResourceLimits</key>` + files + `
	<key>HardResourceLimits</key>` + files + `
</dict>
</plist>
`
}

// enforce keeps the claims to their memory, and the Mac awake while there are any.
func (l *launchd) enforce(orders map[int]report.Order, memoryMB int) {
	l.keepAwake(len(orders) > 0)
	if len(orders) == 0 || time.Since(l.checked) < checkEvery {
		return
	}
	claims := map[int]report.Order{} // by UID
	for slot, o := range orders {
		uid, _, err := l.ids(slot)
		if err != nil {
			slog.Error("limiting a claim", "slot", slot, "err", err)
			continue
		}
		claims[uid] = o
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/top", "-l", "1", "-stats", mactop.Stats).Output()
	l.checked = time.Now()
	if err != nil {
		slog.Error("limiting the claims: top", "err", err)
		return
	}
	for _, p := range beyond(mactop.Parse(string(out)), claims, memoryMB) {
		slog.Warn("killing a process, as its claim uses too much memory", "claim", claims[p.UID].Claim, "pid", p.PID, "mb", p.Bytes>>20)
		kill := exec.Command("/bin/kill", "-9", strconv.Itoa(p.PID))
		kill.Dir = "/"
		// As the user: the PID may be someone else's by now
		kill.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(p.UID), Gid: uint32(p.UID)}} //nolint:gosec // checked by ids
		_ = kill.Run()
	}
}

// beyond are the processes to kill: the biggest one of each claim that is over its limit. If the
// claims are only over what all of them may use, it is one of the claim furthest beyond
// its request.
func beyond(all []mactop.Process, claims map[int]report.Order, memoryMB int) []mactop.Process {
	used, biggest, total := map[int]int{}, map[int]mactop.Process{}, 0
	for _, p := range all {
		if _, ok := claims[p.UID]; !ok {
			continue
		}
		used[p.UID] += int(p.Bytes >> 10)
		total += int(p.Bytes >> 10)
		if p.Bytes > biggest[p.UID].Bytes {
			biggest[p.UID] = p
		}
	}
	var out []mactop.Process
	worst, most := 0, 0
	for _, uid := range slices.Sorted(maps.Keys(used)) {
		if used[uid] > claims[uid].MemoryLimitMB<<10 {
			out = append(out, biggest[uid])
		}
		if over := used[uid] - claims[uid].MemoryMB<<10; over > most {
			worst, most = uid, over
		}
	}
	if len(out) == 0 && most > 0 && memoryMB > 0 && total > memoryMB<<10 {
		out = append(out, biggest[worst])
	}
	return out
}

// keepAwake only does while the Mac is plugged in (-s), and not with the lid closed.
func (l *launchd) keepAwake(on bool) {
	if l.awake != nil && !on {
		_ = l.awake.Process.Kill()
		_ = l.awake.Wait()
		l.awake = nil
	}
	if l.awake == nil && on {
		// It ends with us (-w)
		c := exec.Command("/usr/bin/caffeinate", "-s", "-w", strconv.Itoa(os.Getpid()))
		if err := c.Start(); err != nil {
			slog.Error("keeping the Mac awake", "err", err)
			return
		}
		l.awake = c
	}
}
