package sensor

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func chip(t *testing.T, root, dir, name, label, value string) {
	t.Helper()
	write(t, filepath.Join(root, dir, "name"), name)
	write(t, filepath.Join(root, dir, "temp1_label"), label)
	write(t, filepath.Join(root, dir, "temp1_input"), value)
}

func TestHwmon(t *testing.T) {
	root := t.TempDir()
	chip(t, root, "hwmon0", "amdgpu", "edge", "40000")
	chip(t, root, "hwmon1", "amdgpu", "edge", "51000")
	chip(t, root, "hwmon2", "k10temp", "Tctl", "62125")
	h := Hwmon{Root: root}
	if v, err := h.Read("amdgpu/edge"); err != nil || v != 51 {
		t.Fatalf("%v, %v, want the hotter of both", v, err)
	}
	if v, err := h.Read("k10temp/Tctl"); err != nil || v != 62.125 {
		t.Fatalf("%v, %v", v, err)
	}
	for _, name := range []string{"k10temp/Tccd1", "nct6775/Tctl", "k10temp"} {
		if _, err := h.Read(name); err == nil {
			t.Errorf("%s: no error", name)
		}
	}

	// The driver comes back under another number
	if err := os.RemoveAll(filepath.Join(root, "hwmon2")); err != nil {
		t.Fatal(err)
	}
	chip(t, root, "hwmon7", "k10temp", "Tctl", "70000")
	if _, err := h.Read("k10temp/Tctl"); err == nil {
		t.Fatal("read a sensor that is gone")
	}
	if v, err := h.Read("k10temp/Tctl"); err != nil || v != 70 {
		t.Fatalf("%v, %v, want the renumbered sensor", v, err)
	}

	write(t, filepath.Join(root, "hwmon7", "temp1_input"), "0")
	if _, err := h.Read("k10temp/Tctl"); err == nil {
		t.Fatal("believed 0°C")
	}
}
