package logins

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
	m := find(bad)
	if m == nil || m.owner != os.Getuid() {
		t.Fatalf("not listed: %+v", m)
	}
	if v := find(victim); v == nil || !v.isAt(victim) || m.isAt(bad) {
		t.Error("a path is taken for the volume that was there")
	}
	if err := unmount(*m); err != nil {
		t.Error(err)
	}
	if find(bad) != nil {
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
