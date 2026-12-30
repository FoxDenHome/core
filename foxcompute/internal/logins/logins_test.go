package logins

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

type fake struct {
	homes   string
	up      map[int]string
	starts  int
	failing bool
	blocked error
	silent  bool  // systemd doesn't answer
	limits  []int // MemoryLimitMB of each change
	all     []int // limits of all claims together
	battery bool
	locks   int // that are held
	lost    chan error
}

func (f *fake) start(slot int, o report.Order) error {
	if f.failing {
		return errors.New("no")
	}
	f.starts++
	f.up[slot] = o.Claim
	return nil
}
func (f *fake) limit(_ int, o report.Order) error {
	f.limits = append(f.limits, o.MemoryLimitMB)
	return nil
}
func (f *fake) limitAll(memoryMB int) error {
	if f.failing {
		return errors.New("no")
	}
	f.all = append(f.all, memoryMB)
	return nil
}
func (f *fake) allowed() error                    { return f.blocked }
func (f *fake) enforce(map[int]report.Order, int) {}
func (f *fake) environment(int) string            { return "A=b" }
func (f *fake) dir(slot int) string               { return filepath.Join(f.homes, strconv.Itoa(slot)) }
func (f *fake) home(slot int) string              { return filepath.Join(f.dir(slot), "home") }
func (f *fake) makeHome(slot, uid, gid int) error { return makeDirs(f.dir(slot), uid, gid) }
func (f *fake) deleteHome(slot int) error         { return removeDirs(f.dir(slot)) }
func (f *fake) onBattery() bool                   { return f.battery }
func (f *fake) inhibit() (*lock, error) {
	if f.failing {
		return nil, errors.New("no")
	}
	f.locks++
	f.lost = make(chan error, 1)
	return &lock{release: func() { f.locks-- }, lost: f.lost}, nil
}
func (f *fake) stop(slot int) error { delete(f.up, slot); return nil }
func (f *fake) running(slot int) (bool, error) {
	if f.silent {
		return false, errors.New("no answer")
	}
	return f.up[slot] != "", nil
}
func (f *fake) ids(int) (uid, gid int, err error) { return os.Getuid(), os.Getgid(), nil }
func (f *fake) hostKey(file string) error {
	return errors.Join(os.WriteFile(file, []byte("private"), 0o600), os.WriteFile(file+".pub", []byte("public\n"), 0o600))
}

type env struct {
	*Manager
	t   *testing.T
	sys *fake
	at  time.Time
}

func newEnv(t *testing.T) *env {
	dir := t.TempDir()
	e := &env{t: t, sys: &fake{homes: dir + "/homes", up: map[int]string{}}, at: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	e.restart(Config{Slots: 2, Port: 2300, User: "u", Dir: dir + "/homes", RunDir: dir + "/run", Orders: dir + "/orders"})
	if err := errors.Join(os.Mkdir(e.cfg.Dir, 0o755), os.Mkdir(e.cfg.RunDir, 0o755)); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) restart(cfg Config) {
	e.Manager = New(cfg)
	e.Manager.sys = e.sys
	e.now = func() time.Time { return e.at }
}

func (e *env) order(o ...report.Order) {
	e.t.Helper()
	b, err := json.Marshal(report.Orders{Claims: o})
	if err == nil {
		err = os.WriteFile(e.cfg.Orders, b, 0o600)
	}
	if err != nil {
		e.t.Fatal(err)
	}
	e.readOrders()
}

func (e *env) step() {
	e.t.Helper()
	for slot := 1; slot <= e.cfg.Slots; slot++ {
		if err := e.reconcile(slot); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) claim(id string, slot int) report.Order {
	return report.Order{Claim: id, Slot: slot, Threads: 1, MemoryMB: 100, MemoryLimitMB: 125, CPULimitPercent: 150, OOMScoreAdjust: 900, Expires: e.at.Add(time.Hour), Keys: []string{"ssh-ed25519 AAAA"}}
}

func (e *env) file(slot string) string { return filepath.Join(e.cfg.Dir, slot, "home", "file") }

func (e *env) put(slot string) {
	e.t.Helper()
	if err := os.WriteFile(e.file(slot), nil, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func TestLoginsComeAndGo(t *testing.T) {
	e := newEnv(t)
	e.order(e.claim("c-a", 1), e.claim("c-b", 2))
	e.step()
	if string(e.statusJSON()) != `[{"claim":"c-a","host_key":"public"},{"claim":"c-b","host_key":"public"}]` {
		t.Errorf("%s", e.statusJSON())
	}
	e.put("1")
	e.step()
	if e.sys.starts != 2 {
		t.Errorf("started %d", e.sys.starts)
	}

	// Another claim gets nothing of the last one's
	e.order(e.claim("c-c", 1), e.claim("c-b", 2))
	e.step()
	if exists(e.file("1")) || e.sys.up[1] != "c-c" || e.sys.up[2] != "c-b" {
		t.Errorf("%+v", e.sys.up)
	}
	e.order()
	e.step()
	if len(e.sys.up) != 0 || exists(filepath.Join(e.cfg.Dir, "1")) || exists(filepath.Join(e.cfg.RunDir, "2")) || string(e.statusJSON()) != "[]" {
		t.Errorf("left something: %+v %s", e.sys.up, e.statusJSON())
	}
}

func TestRestartKeepsLogins(t *testing.T) {
	e := newEnv(t)
	e.order(e.claim("c-a", 1))
	e.step()
	e.put("1")
	if err := os.Remove(e.cfg.Orders); err != nil {
		t.Fatal(err)
	}
	e.restart(e.cfg)
	e.readOrders() // the agent has none yet
	e.step()
	if e.sys.starts != 1 || !exists(e.file("1")) || string(e.statusJSON()) != `[{"claim":"c-a","host_key":"public"}]` {
		t.Errorf("starts %d, %s", e.sys.starts, e.statusJSON())
	}
	e.sys.up = map[int]string{} // a reboot
	e.step()
	if e.sys.starts != 2 || !exists(e.file("1")) {
		t.Errorf("starts %d", e.sys.starts)
	}
	// The hub isn't needed for the end of a claim
	e.at = e.at.Add(time.Hour)
	e.step()
	if len(e.sys.up) != 0 || exists(e.file("1")) {
		t.Error("a claim goes on after its end")
	}
}

func TestExpiredIsNotEnforced(t *testing.T) {
	e := newEnv(t)
	o := e.claim("c-b", 2)
	o.Expires = e.at.Add(2 * time.Hour)
	e.order(e.claim("c-a", 1), o)
	e.at = e.at.Add(time.Hour)
	if got := e.currentOrders(); len(got) != 1 || got[2].Claim != "c-b" {
		t.Errorf("%+v", got)
	}
}

func TestEndAll(t *testing.T) {
	e := newEnv(t)
	e.order(e.claim("c-a", 1), e.claim("c-b", 2))
	e.step()
	if err := e.EndAll(); err != nil || len(e.sys.up) != 0 || exists(filepath.Join(e.cfg.Dir, "1")) || exists(filepath.Join(e.cfg.Dir, "2")) {
		t.Errorf("%v, up %v", err, e.sys.up)
	}
}

func TestRenewed(t *testing.T) {
	e := newEnv(t)
	o := e.claim("c-a", 1)
	e.order(o)
	e.step()
	o.Expires, o.Keys = o.Expires.Add(time.Hour), []string{"ssh-ed25519 BBBB"}
	e.order(o)
	e.step()
	e.at = e.at.Add(90 * time.Minute)
	e.step()
	keys, _ := os.ReadFile(filepath.Join(e.cfg.RunDir, "1", "authorized_keys"))
	if e.sys.starts != 1 || len(e.sys.up) != 1 || string(keys) != "ssh-ed25519 BBBB\n" {
		t.Errorf("%d %v %s", e.sys.starts, e.sys.up, keys)
	}
}

func TestLimitsChange(t *testing.T) {
	e := newEnv(t)
	o := e.claim("c-a", 1)
	o.MemoryLimitMB = 325
	e.order(o)
	e.step()
	e.put("1")
	o.MemoryLimitMB = 110
	e.order(o)
	e.step()
	e.step()
	if e.sys.starts != 1 || !exists(e.file("1")) || !slices.Equal(e.sys.limits, []int{110}) {
		t.Errorf("starts %d, limits %v", e.sys.starts, e.sys.limits)
	}
}

func TestLimitOfAll(t *testing.T) {
	e := newEnv(t)
	step := func(memoryMB int) {
		t.Helper()
		b, err := json.Marshal(report.Orders{MemoryMB: memoryMB})
		if err = errors.Join(err, os.WriteFile(e.cfg.Orders, b, 0o600)); err != nil {
			t.Fatal(err)
		}
		e.readOrders()
		if err := e.limitAll(); (err != nil) != e.sys.failing {
			t.Fatal(err)
		}
	}
	step(0)
	e.sys.failing = true
	step(1000)
	e.sys.failing = false
	step(1000)
	step(1000)
	step(0)
	step(2000)
	if !slices.Equal(e.sys.all, []int{1000, 2000}) {
		t.Errorf("%v", e.sys.all)
	}
}

func TestNoAnswerEndsNothing(t *testing.T) {
	e := newEnv(t)
	e.order(e.claim("c-a", 1))
	e.step()
	e.sys.silent = true
	if err := e.reconcile(1); err == nil {
		t.Error("no error")
	}
	e.sys.silent = false
	e.step()
	if e.sys.starts != 1 || e.sys.up[1] != "c-a" {
		t.Errorf("starts %d, up %v", e.sys.starts, e.sys.up)
	}
}

func TestLimits(t *testing.T) {
	for want, o := range map[string]report.Order{
		"CPUQuota=800% CPUWeight=20 MemoryMax=900M MemorySwapMax=0":       {Threads: 2, MemoryMB: 100, MemoryLimitMB: 900, CPULimitPercent: 800},
		"CPUQuota=300000% CPUWeight=10000 MemoryMax=100M MemorySwapMax=0": {Threads: 2000, MemoryMB: 100, MemoryLimitMB: 100, CPULimitPercent: 300000},
	} {
		if got := strings.Join(limits(o), " "); got != want {
			t.Errorf("%s, not %s", got, want)
		}
	}
}

func TestGPU(t *testing.T) {
	s := systemd{Config{GPUGroups: []string{"render", "video"}}}
	with := s.gpu(report.Order{GPU: true})
	for _, want := range []string{"DevicePolicy=closed", "DeviceAllow=char-drm rw", "SupplementaryGroups=render video"} {
		if !slices.Contains(with, want) {
			t.Errorf("no %s in %v", want, with)
		}
	}
	got := s.gpu(report.Order{})
	if !slices.Contains(got, "DevicePolicy=closed") || slices.ContainsFunc(got, func(p string) bool {
		return strings.HasPrefix(p, "SupplementaryGroups=") || (strings.HasPrefix(p, "DeviceAllow=") && (strings.Contains(p, "dr") || strings.Contains(p, "nvidia")))
	}) {
		t.Errorf("%v", got)
	}
}

func TestUntrusted(t *testing.T) {
	e := newEnv(t)
	o := e.claim("c-a", 1)
	e.order(o)
	e.step()
	if e.status[1].Untrusted {
		t.Error("says it is off the network, which it isn't")
	}
	// Made by an older version that didn't know about it
	o.Untrusted = true
	e.order(o)
	e.step()
	if e.sys.starts != 2 || !e.status[1].Untrusted {
		t.Errorf("starts %d, %+v", e.sys.starts, e.status[1])
	}
	e.restart(e.cfg)
	e.order(o)
	e.step()
	if e.sys.starts != 2 || !e.status[1].Untrusted {
		t.Errorf("after a restart: starts %d, %+v", e.sys.starts, e.status[1])
	}
	if err := (systemd{}).start(1, o); err == nil {
		t.Error("started without a way to keep it off the network")
	}
	if len((systemd{}).untrusted(1, e.claim("c-a", 1))) != 0 {
		t.Error("changes other claims")
	}
}

func TestFailedStart(t *testing.T) {
	e := newEnv(t)
	e.sys.failing = true
	e.order(e.claim("c-a", 1))
	if e.reconcile(1) == nil || e.status[1].Error == "" {
		t.Errorf("%s", e.statusJSON())
	}
	e.sys.failing = false
	e.step()
	if e.status[1].HostKey == "" || e.status[1].Error != "" {
		t.Errorf("%s", e.statusJSON())
	}
}

func TestBadOrders(t *testing.T) {
	e := newEnv(t)
	for name, change := range map[string]func(*report.Order){
		"ID": func(o *report.Order) { o.Claim = "c-a/../b" }, "newline": func(o *report.Order) { o.Claim = "c-a\nPermitRootLogin yes" },
		"slot": func(o *report.Order) { o.Slot = 3 }, "no slot": func(o *report.Order) { o.Slot = 0 },
		"threads": func(o *report.Order) { o.Threads = 0 }, "memory": func(o *report.Order) { o.MemoryMB = 0 },
		"no limit": func(o *report.Order) { o.MemoryLimitMB = 0 }, "no CPU limit": func(o *report.Order) { o.CPULimitPercent = 0 }, "no OOM score": func(o *report.Order) { o.OOMScoreAdjust = 0 },
		"limit below": func(o *report.Order) { o.MemoryLimitMB = 99 }, "limit": func(o *report.Order) { o.MemoryLimitMB = 1<<30 + 1 },
		"CPU limit below": func(o *report.Order) { o.CPULimitPercent = 99 }, "OOM score": func(o *report.Order) { o.OOMScoreAdjust = -1000 },
		"key": func(o *report.Order) { o.Keys = []string{"ssh-ed25519 AAAA\nssh-ed25519 BBBB"} }, "too long": func(o *report.Order) { o.Expires = e.at.Add(48 * time.Hour) },
	} {
		o := e.claim("c-a", 1)
		change(&o)
		if e.check(o) == nil {
			t.Errorf("%s: took %+v", name, o)
		}
	}
	// Neither a broken file nor somebody else's is an order to end everything
	e.order(e.claim("c-a", 1))
	if err := os.WriteFile(e.cfg.Orders, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.readOrders()
	if len(e.orders) != 1 {
		t.Error("lost the orders")
	}
	if err := errors.Join(os.Remove(e.cfg.Orders), os.Symlink("/etc/passwd", e.cfg.Orders)); err != nil {
		t.Fatal(err)
	}
	e.readOrders()
	if len(e.orders) != 1 {
		t.Error("followed a symlink")
	}
}

func TestBlocked(t *testing.T) {
	dir := t.TempDir()
	sys := &fake{homes: dir, up: map[int]string{}, blocked: errors.New("ask a person")}
	m := &Manager{cfg: Config{Dir: dir, Status: filepath.Join(dir, "status.json")}, sys: sys, now: time.Now}
	file := filepath.Join(dir, report.Blocked)
	done, stop := context.WithCancel(t.Context())
	stop() // it would start the program again
	if err := m.waitAllowed(done); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "ask a person\n" {
		t.Errorf("%q %v", b, err)
	}
	sys.blocked = nil
	if err := m.waitAllowed(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Error("still blocked", err)
	}
}

func TestNoSecrets(t *testing.T) {
	dir := t.TempDir()
	behind, link := filepath.Join(dir, "secrets.d"), filepath.Join(dir, "secrets")
	if err := errors.Join(os.Mkdir(behind, 0o700), os.Symlink(behind, link)); err != nil {
		t.Fatal(err)
	}
	got := noSecrets([]string{link, behind, filepath.Join(dir, "missing")})
	if want := []string{"TemporaryFileSystem=" + behind + ":mode=0755,ro"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
