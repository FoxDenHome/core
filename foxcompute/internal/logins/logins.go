// Package logins gives every claim on a machine a login of its own, and leaves
// nothing of it behind. It runs as root, and takes its orders from a file that
// the agent, which isn't root, writes: they are checked like any other input.
//
// A login is one of a fixed number of users (slots) with their own UID and
// subordinate UIDs, and an SSH server that runs as that user in a systemd unit.
// All that is started over it stays in that unit, which has the claim's limits. On macOS
// it is a job of launchd's instead, and all that the user runs.
package logins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

const (
	// The hub's claims are at most a day long
	longest    = 25 * time.Hour
	retryAfter = 30 * time.Second
	askAgain   = 5 * time.Second // whether we are allowed now

	maxThreads  = 1 << 16
	maxMemoryMB = 1 << 30
)

type Config struct {
	Slots  int
	Port   int    // slot N listens on Port+N
	User   string // slot N's user is User+N, and so is its group
	Dir    string // for the homes, on a disk; only root may write to it
	RunDir string
	Orders string // written by the agent
	Status string // read by the agent
	SSHD   string
	Path   string // PATH in the logins, sshd's own if empty
	// GPUGroups own the devices of the GPUs.
	GPUGroups []string
	// Properties are more of the claims' units, for what depends on the host.
	Properties []string
	// Pasta and SocketProxy (systemd-socket-proxyd) make the network of untrusted
	// claims, which are refused without them.
	Pasta, SocketProxy string
}

// system is what differs between Linux (systemd) and macOS (launchd), and what tests replace.
type system interface {
	start(slot int, o report.Order) error
	limit(slot int, o report.Order) error // changes the limits of what runs
	limitAll(memoryMB int) error          // of all claims together
	// enforce is called every second, for limits that nothing else keeps claims to
	enforce(orders map[int]report.Order, memoryMB int)
	stop(slot int) error
	running(slot int) (bool, error)
	ids(slot int) (uid, gid int, err error)
	hostKey(file string) error   // with the public one in file.pub
	environment(slot int) string // more variables, as in sshd's SetEnv
	home(slot int) string
	// makeHome is also for one that is there already, but maybe not mounted since a reboot
	makeHome(slot, uid, gid int) error
	deleteHome(slot int) error // once the login is stopped
	// allowed fails if a person has to allow this program something first
	allowed() error
	onBattery() bool
	inhibit() (*lock, error) // keeps the machine awake
}

type Manager struct {
	cfg Config
	sys system
	now func() time.Time

	mu     sync.Mutex
	orders map[int]report.Order // by slot
	known  bool                 // whether there were any orders since the start
	status map[int]report.Login

	// What all claims may use together, by the orders and as it is set. Only Run's.
	memoryMB, limitedMB int
	// Until when the machine must not sleep, and what keeps it from that. Only Run's.
	awakeUntil time.Time
	awake      *lock
}

func New(cfg Config) *Manager {
	m := &Manager{cfg: cfg, now: time.Now, orders: map[int]report.Order{}, status: map[int]report.Login{}}
	if runtime.GOOS == "darwin" {
		m.sys = &launchd{cfg: cfg}
	} else {
		m.sys = systemd{cfg}
	}
	return m
}

// Run works until ctx is done. The logins stay: their claims go on.
func (m *Manager) Run(ctx context.Context) error {
	for _, dir := range []string{m.cfg.Dir, m.cfg.RunDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := m.waitAllowed(ctx); err != nil || ctx.Err() != nil {
		return err
	}
	var wg sync.WaitGroup
	for slot := 1; slot <= m.cfg.Slots; slot++ {
		// Each on its own, as deleting a big home takes a while
		wg.Go(func() {
			var failed time.Time
			for ctx.Err() == nil {
				if m.now().Sub(failed) >= retryAfter {
					if err := m.reconcile(slot); err != nil {
						slog.Error("login", "slot", slot, "err", err)
						failed = m.now()
					}
				}
				sleep(ctx, time.Second)
			}
		})
	}
	var last []byte
	var failed, awakeFailed time.Time
	for ctx.Err() == nil {
		m.readOrders()
		if m.now().Sub(awakeFailed) >= retryAfter {
			if err := m.keepAwake(); err != nil {
				slog.Error("keeping the machine awake", "err", err)
				awakeFailed = m.now()
			}
		}
		if m.now().Sub(failed) >= retryAfter {
			if err := m.limitAll(); err != nil {
				slog.Error("limiting all claims", "err", err)
				failed = m.now()
			}
		}
		m.sys.enforce(m.currentOrders(), m.memoryMB)
		if now := m.statusJSON(); !slices.Equal(now, last) {
			if err := writeFile(m.cfg.Status, now, 0o644, 0); err != nil {
				slog.Error("writing the status", "err", err)
			} else {
				last = now
			}
		}
		sleep(ctx, time.Second)
	}
	if m.awake != nil {
		m.awake.release()
	}
	wg.Wait()
	return nil
}

// waitAllowed returns once logins can be made. Until then the agent reports that there are none here.
func (m *Manager) waitAllowed(ctx context.Context) error {
	blocked := filepath.Join(filepath.Dir(m.cfg.Status), report.Blocked)
	reason := m.sys.allowed()
	if reason == nil {
		if err := os.Remove(blocked); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if _, err := os.Lstat(blocked); errors.Is(err, fs.ErrNotExist) { // the first time
		slog.Error("logins can't be made here", "err", reason)
		if err := writeFile(blocked, []byte(reason.Error()+"\n"), 0o644, 0); err != nil {
			return err
		}
		if err := m.EndAll(); err != nil { // the hub ends the claims, too
			slog.Error("ending the claims", "err", err)
		}
	}
	sleep(ctx, askAgain)
	if ctx.Err() != nil {
		return nil
	}
	// What a program is allowed may only count from its next start
	program, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(program, os.Args, os.Environ())
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// readOrders keeps the orders there are if there's no file: the agent is
// restarting, or can't reach the hub. Claims still end on time then.
func (m *Manager) readOrders() {
	f, err := os.OpenFile(m.cfg.Orders, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var o report.Orders
	if err == nil {
		defer f.Close() //nolint:errcheck
		err = json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&o)
	}
	if err != nil {
		slog.Error("reading the orders", "err", err)
		return
	}
	orders := map[int]report.Order{}
	for _, c := range o.Claims {
		if err := m.check(c); err != nil {
			slog.Error("refusing an order", "claim", c.Claim, "err", err)
			continue
		}
		orders[c.Slot] = c
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.orders, m.known = orders, true
	m.awakeUntil = o.AwakeUntil
	if latest := m.now().Add(longest); m.awakeUntil.After(latest) {
		m.awakeUntil = latest
	}
	if o.MemoryMB > 0 && o.MemoryMB <= maxMemoryMB {
		m.memoryMB = o.MemoryMB
	}
}

// currentOrders are those that aren't over, which they also are if the hub can't say so.
func (m *Manager) currentOrders() map[int]report.Order {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[int]report.Order{}
	for slot, o := range m.orders {
		if m.now().Before(o.Expires) {
			out[slot] = o
		}
	}
	return out
}

// EndAll ends all claims and deletes what they have, for when this is uninstalled. It must not run already.
func (m *Manager) EndAll() error {
	var errs []error
	for slot := 1; slot <= m.cfg.Slots; slot++ {
		_, _, err := m.sys.ids(slot)
		if _, unknown := errors.AsType[user.UnknownUserError](err); unknown {
			continue // half installed
		}
		errs = append(errs, m.clean(slot))
	}
	return errors.Join(errs...)
}

func (m *Manager) limitAll() error {
	if m.memoryMB == m.limitedMB {
		return nil
	}
	if err := m.sys.limitAll(m.memoryMB); err != nil {
		return err
	}
	m.limitedMB = m.memoryMB
	return nil
}

var (
	claimID   = regexp.MustCompile(`^c-[a-z0-9]{1,32}$`)
	publicKey = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com) [A-Za-z0-9+/]+={0,2}$`)
)

func (m *Manager) check(o report.Order) error {
	switch {
	case !claimID.MatchString(o.Claim):
		return errors.New("bad claim ID")
	case o.Slot < 1 || o.Slot > m.cfg.Slots:
		return fmt.Errorf("no slot %d", o.Slot)
	case o.Threads < 1 || o.Threads > maxThreads || o.MemoryMB < 1 || o.MemoryMB > maxMemoryMB:
		return errors.New("bad limits")
	case o.MemoryLimitMB < o.MemoryMB || o.MemoryLimitMB > maxMemoryMB:
		return errors.New("bad memory limit")
	case o.CPULimitPercent < 100*o.Threads || o.CPULimitPercent > 100*maxThreads:
		return errors.New("bad CPU limit")
	case o.OOMScoreAdjust < 500 || o.OOMScoreAdjust > 1000:
		return errors.New("bad OOM score")
	case o.Expires.Sub(m.now()) > longest:
		return errors.New("lasts too long")
	}
	for _, k := range o.Keys {
		if !publicKey.MatchString(k) {
			return errors.New("bad public key")
		}
	}
	return nil
}

func (m *Manager) slotDir(slot int) string { return filepath.Join(m.cfg.Dir, fmt.Sprint(slot)) }
func (m *Manager) marker(slot int) string  { return filepath.Join(m.slotDir(slot), "claim.json") }

// reconcile makes a slot what the orders say. The marker says whose it is, so
// that it is cleaned up whatever happened in between.
func (m *Manager) reconcile(slot int) error {
	m.mu.Lock()
	want, wanted := m.orders[slot]
	known := m.known
	m.mu.Unlock()

	cur, err := m.current(slot)
	if err != nil {
		return err
	}
	if !known && cur != nil { // just started: go on with what was
		want, wanted = *cur, true
	}
	wanted = wanted && m.now().Before(want.Expires)

	_, err = os.Lstat(m.slotDir(slot))
	if err == nil && (cur == nil || !wanted || want.Claim != cur.Claim || want.Untrusted != cur.Untrusted) {
		m.set(slot, nil)
		if err := m.clean(slot); err != nil {
			return err
		}
		cur = nil
	}
	if !wanted {
		m.set(slot, nil)
		return nil
	}
	running := false
	if cur != nil {
		if running, err = m.sys.running(slot); err != nil {
			return err
		}
	}
	if running && !m.ready(want.Claim, slot) { // we were restarted, the login wasn't
		if key, err := m.publicKey(slot); err == nil {
			m.set(slot, &report.Login{Claim: want.Claim, HostKey: key, Untrusted: want.Untrusted})
		} else {
			running = false
		}
	}
	if running {
		limited := slices.Equal(limits(*cur), limits(want))
		if limited && slices.Equal(cur.Keys, want.Keys) && cur.Expires.Equal(want.Expires) {
			return nil
		}
		if !limited { // other claims came or went
			if err := m.sys.limit(slot, want); err != nil {
				return err
			}
		}
		// sshd reads the keys at every login
		_, gid, err := m.sys.ids(slot)
		if err != nil {
			return err
		}
		if err := m.writeKeys(slot, gid, want.Keys); err != nil {
			return err
		}
		return m.mark(slot, want)
	}
	hostKey, err := m.setUp(slot, want, cur == nil)
	if err != nil {
		m.set(slot, &report.Login{Claim: want.Claim, Error: "the login could not be made; a person has to look at the logs of foxcompute-logins there"})
		return err
	}
	m.set(slot, &report.Login{Claim: want.Claim, HostKey: hostKey, Untrusted: want.Untrusted})
	slog.Info("login ready", "slot", slot, "claim", want.Claim)
	return nil
}

func (m *Manager) ready(claim string, slot int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status[slot].Claim == claim && m.status[slot].HostKey != ""
}

func (m *Manager) set(slot int, l *report.Login) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l == nil {
		delete(m.status, slot)
	} else {
		m.status[slot] = *l
	}
}

func (m *Manager) statusJSON() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []report.Login{}
	for slot := 1; slot <= m.cfg.Slots; slot++ {
		if l, ok := m.status[slot]; ok {
			out = append(out, l)
		}
	}
	b, _ := json.Marshal(out) // can't fail
	return b
}

func (m *Manager) current(slot int) (*report.Order, error) {
	b, err := os.ReadFile(m.marker(slot))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var o report.Order
	if json.Unmarshal(b, &o) != nil {
		return nil, nil // whatever it was, it has to go
	}
	return &o, nil
}

func (m *Manager) mark(slot int, o report.Order) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return writeFile(m.marker(slot), b, 0o600, 0)
}

func (m *Manager) clean(slot int) error {
	// Everything the user runs is stopped, so nobody is left who could
	// write to the home while it is deleted
	if err := m.sys.stop(slot); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(m.cfg.RunDir, fmt.Sprint(slot))); err != nil {
		return err
	}
	if err := m.sys.deleteHome(slot); err != nil {
		return err
	}
	slog.Info("cleaned up", "slot", slot)
	return os.RemoveAll(m.slotDir(slot)) // the marker goes last
}

// makeDirs makes a home and a /tmp in a slot's directory.
func makeDirs(slotDir string, uid, gid int) error {
	for name, mode := range map[string]os.FileMode{"home": 0o700, "tmp": 0o700 | os.ModeSticky} {
		dir := filepath.Join(slotDir, name)
		err := os.Mkdir(dir, 0o700)
		if errors.Is(err, fs.ErrExist) {
			continue // after a reboot
		}
		if err == nil {
			err = errors.Join(os.Chmod(dir, mode), os.Lchown(dir, uid, gid))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// removeDirs doesn't follow symlinks.
func removeDirs(slotDir string) error {
	if err := os.RemoveAll(filepath.Join(slotDir, "home")); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(slotDir, "tmp"))
}

func (m *Manager) writeKeys(slot, gid int, keys []string) error {
	return writeFile(filepath.Join(m.cfg.RunDir, fmt.Sprint(slot), "authorized_keys"), []byte(strings.Join(keys, "\n")+"\n"), 0o640, gid)
}

func (m *Manager) setUp(slot int, o report.Order, fresh bool) (hostKey string, err error) {
	uid, gid, err := m.sys.ids(slot)
	if err != nil {
		return "", err
	}
	if err := m.sys.stop(slot); err != nil {
		return "", err
	}
	if fresh {
		if err := os.MkdirAll(m.slotDir(slot), 0o755); err != nil {
			return "", err
		}
		if err := m.mark(slot, o); err != nil {
			return "", err
		}
	}
	if err := m.sys.makeHome(slot, uid, gid); err != nil {
		return "", err
	}

	run := filepath.Join(m.cfg.RunDir, fmt.Sprint(slot))
	if err := os.RemoveAll(run); err != nil {
		return "", err
	}
	if err := os.Mkdir(run, 0o750); err != nil {
		return "", err
	}
	if err := errors.Join(os.Chown(run, 0, gid), os.Chmod(run, 0o750)); err != nil && os.Getuid() == 0 {
		return "", err
	}
	keyFile := filepath.Join(run, "host_key")
	if err := m.sys.hostKey(keyFile); err != nil {
		return "", err
	}
	private, err := os.ReadFile(keyFile)
	if err != nil {
		return "", err
	}
	if err := writeFile(keyFile, private, 0o640, gid); err != nil {
		return "", err
	}
	if err := m.writeKeys(slot, gid, o.Keys); err != nil {
		return "", err
	}
	// The builds run in the Nix daemon, outside of the claim's limits
	nix := fmt.Sprintf("cores = %d\nmax-jobs = 1\n", o.Threads)
	if o.Untrusted {
		nix += untrustedNix(m.sys.home(slot))
		if err := writeFile(filepath.Join(run, "resolv.conf"), []byte(untrustedResolvers), 0o644, 0); err != nil {
			return "", err
		}
	}
	if err := writeFile(filepath.Join(run, "nix.conf"), []byte(nix), 0o640, gid); err != nil {
		return "", err
	}
	if err := writeFile(filepath.Join(run, "sshd_config"), []byte(m.sshdConfig(slot, o)), 0o640, gid); err != nil {
		return "", err
	}
	if err := m.sys.start(slot, o); err != nil {
		return "", err
	}
	return m.publicKey(slot)
}

func (m *Manager) publicKey(slot int) (string, error) {
	b, err := os.ReadFile(filepath.Join(m.cfg.RunDir, fmt.Sprint(slot), "host_key.pub"))
	return strings.TrimSpace(string(b)), err
}

func (m *Manager) sshdConfig(slot int, o report.Order) string {
	run := filepath.Join(m.cfg.RunDir, fmt.Sprint(slot))
	path := ""
	if m.cfg.Path != "" {
		path = " PATH=" + m.cfg.Path
	}
	listen := ""
	if o.Untrusted { // the proxy is the only way in
		listen = "ListenAddress 127.0.0.1\n"
	}
	return fmt.Sprintf(`%sPort %d
HostKey %s/host_key
AuthorizedKeysFile %s/authorized_keys
AllowUsers %s%d
AuthenticationMethods publickey
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
StrictModes no
PidFile none
PrintMotd no
ClientAliveInterval 60
ClientAliveCountMax 10
MaxSessions 100
Subsystem sftp internal-sftp
SetEnv FOXCOMPUTE_CLAIM=%s OMP_NUM_THREADS=%d NIX_USER_CONF_FILES=%s/nix.conf %s%s
`, listen, m.cfg.Port+slot, run, run, m.cfg.User, slot, o.Claim, o.Threads, run, m.sys.environment(slot), path)
}

func writeFile(path string, b []byte, mode os.FileMode, gid int) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if os.Getuid() == 0 { // not in tests
		if err := os.Chown(tmp, 0, gid); err != nil {
			return err
		}
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// lookup is the UID and GID of a user.
func lookup(name string) (uid, gid int, err error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	if uid, err = strconv.Atoi(u.Uid); err != nil {
		return 0, 0, err
	}
	gid, err = strconv.Atoi(u.Gid)
	return uid, gid, err
}

func generateKey(file string) error {
	return command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", file)
}

// answers waits for the SSH server of a login that was just started.
func answers(port int) error {
	var err error
	for range 50 {
		if err = greeted(fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("the SSH server doesn't answer: %w", err)
}

func command(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}
