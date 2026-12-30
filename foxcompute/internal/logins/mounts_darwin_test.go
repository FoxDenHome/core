package logins

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What a claim can do to mislead whoever unmounts its disk images: a newline in the path, and a parent
// that was renamed, with a symlink to somebody else's in its place.
func TestUnmount(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	attach := func(name, path string) {
		t.Helper()
		image := filepath.Join(dir, name+".dmg")
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("hdiutil", "create", "-quiet", "-size", "5m", "-fs", "HFS+", "-volname", name, image).CombinedOutput(); err != nil {
			t.Skipf("no disk images here: %v: %s", err, out)
		}
		if out, err := exec.Command("hdiutil", "attach", "-quiet", "-nobrowse", "-mountpoint", path, image).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	// Only those of this test: everything else that is mounted is somebody's
	find := func(path string) *mount {
		t.Helper()
		all, err := mounts()
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range all {
			if m.path == path && strings.HasPrefix(m.path, dir+"/") {
				return &m
			}
		}
		return nil
	}
	victim, bad := filepath.Join(dir, "victim", "vol\nx on "), filepath.Join(dir, "claim", "vol\nx on ")
	attach("victim", victim)
	t.Cleanup(func() {
		if m := find(victim); m != nil {
			if err := unmount(*m); err != nil {
				t.Error(err)
			}
		}
	})
	attach("claim", bad)
	if err := os.Rename(filepath.Join(dir, "claim"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "victim"), filepath.Join(dir, "claim")); err != nil {
		t.Fatal(err)
	}
	// Older versions of macOS list it where it was mounted, macOS 27 where it is now
	findBad := func() *mount {
		if m := find(bad); m != nil {
			return m
		}
		return find(filepath.Join(dir, "moved", filepath.Base(bad)))
	}
	m := findBad()
	if m == nil || m.owner != os.Getuid() {
		t.Fatalf("not listed: %+v", m)
	}
	if v := find(victim); v == nil || !v.isAt(victim) || m.isAt(bad) {
		t.Error("a path is taken for the volume that was there")
	}
	if err := unmount(*m); err != nil {
		t.Error(err)
	}
	if findBad() != nil {
		t.Error("still mounted")
	}
	if exists(m.device) {
		t.Error("still attached")
	}
	if find(victim) == nil {
		t.Error("unmounted somebody else's")
	}
	wrong := *find(victim)
	wrong.owner++
	if unmount(wrong) == nil || find(victim) == nil {
		t.Error("unmounted another user's")
	}
}

// Its home comes back after a reboot, and is gone with the claim, with what is protected in it.
func TestHome(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := &launchd{cfg: Config{Dir: dir, User: "foxcompute-gotest-"}}
	if err := os.Mkdir(filepath.Join(dir, "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := l.deleteHome(1); err != nil {
			t.Error(err)
		}
	})
	if err := l.deleteHome(1); err != nil {
		t.Error("one that was never made", err)
	}
	file := filepath.Join(l.home(1), "Library", "Preferences", "file")
	real := ""
	for _, fresh := range []bool{true, false} {
		if err := l.makeHome(1, os.Getuid(), os.Getgid()); err != nil {
			t.Fatal(err)
		}
		before := real
		if real, err = filepath.EvalSymlinks(l.home(1)); err != nil || real == before {
			t.Errorf("the home is at %q again: %v", real, err) // where macOS wouldn't let it
		}
		if mounted, err := l.mounted(filepath.Dir(real)); err != nil || !mounted || owner(real) != os.Getuid() {
			t.Error("not mounted", err)
		}
		if exists(file) == fresh {
			t.Errorf("fresh %v, but there is a file: %v", fresh, exists(file))
		}
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		if err := l.detachHome(1); err != nil || exists(file) || exists(filepath.Dir(real)) {
			t.Error("still mounted", err)
		}
	}
	if err := l.deleteHome(1); err != nil || exists(l.image(1)) {
		t.Error("still there", err)
	}
	if err := l.makeHome(1, os.Getuid(), os.Getgid()); err != nil || exists(file) {
		t.Error("the next claim gets the last one's files", err)
	}
}

func TestNewest(t *testing.T) {
	dir := t.TempDir()
	for i, name := range []string{"b", "a", "big"} {
		content := []byte(name)
		if name == "big" {
			content = make([]byte, 2<<20)
		}
		file, at := filepath.Join(dir, name), time.Unix(int64(1000+i), 0)
		if err := errors.Join(os.WriteFile(file, content, 0o600), os.Chtimes(file, at, at)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if got := string(newest(dir + "/*")); got != "a" {
		t.Errorf("%.20q", got)
	}
	if newest(dir+"/none*") != nil {
		t.Error("something out of nothing")
	}
}
