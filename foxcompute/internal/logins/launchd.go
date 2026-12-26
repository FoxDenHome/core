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
// Its home is a disk image, which limits what it can store and is deleted at once. macOS protects the homes of
// all users, even from root, so that the next claim can get a new one takes Full Disk Access, which only a person can give.
//
// The limits are weaker than systemd's: memory is only looked at every few seconds, and
// CPU time isn't limited at all, but the claims' processes have a low priority.
type launchd struct {
	cfg     Config
	checked time.Time
	awake   *exec.Cmd
	asleep  chan struct{} // closed once awake has ended
}

const (
	checkEvery = 5 * time.Second
	// kill -1 as the user gets all that it runs, so it must never be a person's or the system's
	firstUID = 60000
	// homeSize is the most a claim can store. The image only takes what is used
	homeSize = "200g"
)

func label(slot int) string { return fmt.Sprintf("network.foxden.foxcompute-claim-%d", slot) }

// allowed says whether we have Full Disk Access. There is no call for that, but this file takes it, and is on every Mac.
func (l *launchd) allowed() error {
	f, err := os.Open("/Library/Application Support/com.apple.TCC/TCC.db")
	if err != nil {
		return fmt.Errorf("no Full Disk Access (System Settings, Privacy & Security): %w", err)
	}
	return f.Close()
}

func (l *launchd) ids(slot int) (uid, gid int, err error) {
	uid, gid, err = lookup(fmt.Sprint(l.cfg.User, slot))
	if err == nil && (uid < firstUID || gid < firstUID) {
		err = fmt.Errorf("%s%d has the UID %d and GID %d, which can't be a claim's", l.cfg.User, slot, uid, gid)
	}
	return uid, gid, err
}

// environment has no TMPDIR, as Apple's sshd replaces it with the user's directory in /var/folders.
func (l *launchd) environment(int) string {
	// sshd passes on no locale, and much of what builds for Apple's systems wants UTF-8
	return "LANG=en_US.UTF-8"
}

func (l *launchd) hostKey(file string) error { return generateKey(file) }

func (l *launchd) running(slot int) (bool, error) {
	uid, _, err := l.ids(slot)
	if err != nil {
		return false, err
	}
	out, err := exec.Command("/bin/launchctl", "print", fmt.Sprintf("user/%d/%s", uid, label(slot))).CombinedOutput()
	runs, err := jobRuns(string(out), err)
	if err != nil {
		// Whatever launchd says when the user has no domain, as after a reboot: without a process there is no login
		if left, err := processes(uid); err == nil && len(left) == 0 {
			return false, nil
		}
	}
	return runs, err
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
	gone := 0
	for range 100 {
		if left, err = processes(uid); err != nil {
			return err
		}
		if len(left) == 0 {
			// Services of macOS can still start some while the domain goes away
			if gone++; gone < 3 {
				time.Sleep(200 * time.Millisecond)
				continue
			}
			if err := unmountAll(uid); err != nil {
				return err // deleting the home would delete what is on them
			}
			l.cleanShared(uid)
			return l.detachHome(slot)
		}
		gone = 0
		// All of the user's at once, so that none can start another in between. As the user, so
		// that it can't hit anyone else's
		kill := exec.Command("/bin/kill", "-9", "-1")
		kill.Dir = "/"
		kill.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}} //nolint:gosec // checked by ids
		_ = kill.Run()                                                                                               // it may get itself, too
		_ = command("/bin/launchctl", "bootout", fmt.Sprintf("user/%d", uid))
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

// home is the same for all claims of a slot: a symlink to where the image is mounted now, volumes/1.x/home. A new
// directory for every mount is one that nothing of the last claim can still be using.
func (l *launchd) home(slot int) string { return filepath.Join(l.cfg.Dir, "homes", strconv.Itoa(slot)) }

func (l *launchd) image(slot int) string {
	return filepath.Join(l.cfg.Dir, strconv.Itoa(slot), "home.sparseimage")
}

func (l *launchd) makeHome(slot, uid, gid int) error {
	if err := l.detachHome(slot); err != nil {
		return err
	}
	image := l.image(slot)
	name := strconv.Itoa(slot) + "." + strconv.FormatInt(time.Now().UnixNano(), 36)
	volume := filepath.Join(l.cfg.Dir, "volumes", name)
	for _, dir := range []string{filepath.Dir(l.home(slot)), volume} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(image); errors.Is(err, fs.ErrNotExist) {
		part := strings.TrimSuffix(image, ".sparseimage") + ".new.sparseimage"
		if err := os.RemoveAll(part); err != nil {
			return err
		}
		if err := command("/usr/bin/hdiutil", "create", "-type", "SPARSE", "-size", homeSize, "-fs", "APFS",
			"-volname", fmt.Sprint(l.cfg.User, slot), part); err != nil {
			return err
		}
		if err := errors.Join(os.Chmod(part, 0o600), os.Rename(part, image)); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := command("/usr/bin/hdiutil", "attach", "-nobrowse", "-owners", "on", "-mountpoint", volume, image); err != nil {
		return err
	}
	if mounted, err := l.mounted(volume); err != nil || !mounted {
		return fmt.Errorf("%s isn't mounted: %v", volume, err)
	}
	if err := errors.Join(os.Chmod(volume, 0o755), os.WriteFile(filepath.Join(volume, ".metadata_never_index"), nil, 0o600)); err != nil { // for Spotlight
		return err
	}
	// Only ever a whole one: after a crash in between, the image is as good as new
	if _, err := os.Lstat(filepath.Join(volume, "home")); errors.Is(err, fs.ErrNotExist) {
		part := filepath.Join(volume, "new")
		if err := errors.Join(os.RemoveAll(part), fillHome(part, uid, gid), os.Rename(part, filepath.Join(volume, "home"))); err != nil {
			return err
		}
	}
	if err := os.Remove(l.home(slot)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Symlink(filepath.Join("..", "volumes", name, "home"), l.home(slot))
}

// xcodeMappings are lists of Apple's of which simulators and Metal toolchains go with which SDK. Xcode only gets them when a
// person uses it, and without them xcodebuild doesn't take a simulator that is newer than its SDK.
var xcodeMappings = []string{"SDKToSimulatorIndexMapping.plist", "XcodeToMetalToolchainIndexMapping.plist"}

// fillHome makes a home before anything runs that could get in the way.
func fillHome(home string, uid, gid int) error {
	dir := home
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Lchown(dir, uid, gid)); err != nil {
		return err
	}
	for _, sub := range []string{"Library", "Developer", "Xcode"} {
		dir = filepath.Join(dir, sub)
		if err := errors.Join(os.Mkdir(dir, 0o700), os.Lchown(dir, uid, gid)); err != nil {
			return err
		}
	}
	for _, name := range xcodeMappings {
		b := newest("/Users/*/Library/Developer/Xcode/" + name)
		if b == nil {
			continue
		}
		file := filepath.Join(dir, name)
		if err := errors.Join(os.WriteFile(file, b, 0o600), os.Lchown(file, uid, gid)); err != nil {
			return err
		}
	}
	return nil
}

// newest is the content of the newest file, nil if there is none that is small and no symlink.
func newest(pattern string) []byte {
	var best []byte
	var at time.Time
	files, _ := filepath.Glob(pattern) // the pattern is fine
	for _, file := range files {
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 || !info.ModTime().After(at) {
			continue
		}
		if b, err := os.ReadFile(file); err == nil {
			best, at = b, info.ModTime()
		}
	}
	return best
}

// mounted says whether something is mounted on a directory in ours.
func (l *launchd) mounted(dir string) (bool, error) {
	_, volume, err := volumeAt(dir)
	_, above, err2 := volumeAt(l.cfg.Dir)
	return volume != above, errors.Join(err, err2)
}

// detachHome also gets rid of what was mounted before a crash. Only root can change the paths, so here they are safe to go by.
func (l *launchd) detachHome(slot int) error {
	dirs, _ := filepath.Glob(filepath.Join(l.cfg.Dir, "volumes", strconv.Itoa(slot)+".*")) // the pattern is fine
	for _, dir := range dirs {
		mounted, err := l.mounted(dir)
		if err != nil {
			return err
		}
		if mounted {
			if err := command("/usr/bin/hdiutil", "detach", "-force", dir); err != nil {
				return err
			}
		}
		_ = os.Remove(dir) // it is empty. If macOS doesn't let go of it yet, it goes later
	}
	return nil
}

func (l *launchd) deleteHome(slot int) error {
	if err := l.detachHome(slot); err != nil {
		return err
	}
	return os.RemoveAll(l.image(slot))
}

type mount struct {
	owner        int
	volume       int32  // its ID, which is the number of the device if it is on one
	device, path string // as they were when it was mounted, and as the user wanted them
}

// unmountAll is for disk images and the like, which stay when whoever attached them is gone.
func unmountAll(uid int) error {
	all, err := mounts()
	if err != nil {
		return fmt.Errorf("listing what is mounted: %w", err)
	}
	var errs []error
	for _, m := range slices.Backward(all) { // what is mounted in another one first
		if m.owner == uid {
			errs = append(errs, unmount(m))
		}
	}
	return errors.Join(errs...)
}

// unmount doesn't go by the path, which may lead to somebody else's volume by now: directories
// above a mounted volume can be renamed, and replaced with symlinks. This is the volume's root by its ID.
func unmount(m mount) error {
	root := fmt.Sprintf("/.vol/%d/2", uint32(m.volume)) //nolint:gosec // as the kernel has it
	if !m.isAt(root) {
		// Network shares can't be reached like that. Left mounted, somebody has to look at it
		if real, err := filepath.EvalSymlinks(m.path); err != nil || real != m.path || !m.isAt(real) {
			return fmt.Errorf("can't unmount %q of the user %d: it isn't there any more", m.path, m.owner)
		}
		root = m.path
	}
	if err := forceUnmount(root); err != nil {
		return fmt.Errorf("unmounting %q: %w", m.path, err)
	}
	// The name of the device is made up for some filesystems, but not its number
	if info, err := os.Lstat(m.device); err == nil && strings.HasPrefix(m.device, "/dev/disk") {
		if s, ok := info.Sys().(*syscall.Stat_t); ok && uint32(s.Rdev) == uint32(m.volume) { //nolint:gosec,unconvert // differs between systems
			if err := command("/usr/bin/hdiutil", "detach", m.device); err != nil {
				slog.Warn("a disk image stays attached", "err", err) // but not mounted
			}
		}
	}
	return nil
}

// isAt says whether a path is on this volume, and it still belongs to the same user.
func (m mount) isAt(path string) bool {
	owner, volume, err := volumeAt(path)
	return err == nil && owner == m.owner && volume == m.volume
}

// Where every user can leave files, besides its own directory in /var/folders.
var shared = []string{
	"/private/tmp", "/private/var/tmp", "/Users/Shared", "/Library/Caches",
	"/Library/AppStore", "/Library/Preferences/Audio/Data", "/private/var/db/DiagnosticsReporter", "/private/var/db/PanicReporter", "/private/var/db/UpdateMetrics/Events",
}

// cleanShared does what it can: macOS keeps some of what its own services put into /var/folders
// even from root, which mustn't keep the next claim from its login.
func (l *launchd) cleanShared(uid int) {
	clean := func(dir string) {
		if err := l.removeOwned(dir, uid); err != nil {
			slog.Warn("a claim left files that can't be deleted", "err", err)
		}
	}
	for _, dir := range shared {
		clean(dir)
	}
	// The user's own directories for caches and temporary files, which stay as such: macOS only
	// makes them once
	dirs, _ := filepath.Glob("/private/var/folders/*/*") // the pattern is fine
	for _, dir := range dirs {
		if owner(dir) == uid {
			clean(dir)
			for _, sub := range systemDirs {
				if sub = filepath.Join(dir, sub); owner(sub) == uid {
					clean(sub)
				}
			}
		}
	}
}

// systemDirs are what macOS makes in a user's directory in /var/folders.
var systemDirs = []string{"0", "C", "T", "X"}

// removeOwned deletes what a user has in a directory, besides the subdirectories macOS made.
func (l *launchd) removeOwned(dir string, uid int) error {
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return fmt.Errorf("%s isn't a directory any more", dir) // but a way to somewhere else
	}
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
		if owner(path) != uid || (strings.HasPrefix(dir, "/private/var/folders/") && slices.Contains(systemDirs, e.Name())) {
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
	<key>WorkingDirectory</key>` + text(l.home(slot)) + `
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
	if l.awake != nil {
		if !on {
			_ = l.awake.Process.Kill()
			<-l.asleep
		}
		select {
		case <-l.asleep: // or someone else ended it
			l.awake = nil
		default:
		}
	}
	if l.awake == nil && on {
		// It ends with us (-w)
		c := exec.Command("/usr/bin/caffeinate", "-s", "-w", strconv.Itoa(os.Getpid()))
		if err := c.Start(); err != nil {
			slog.Error("keeping the Mac awake", "err", err)
			return
		}
		ended := make(chan struct{})
		go func() {
			_ = c.Wait()
			close(ended)
		}()
		l.awake, l.asleep = c, ended
	}
}
