package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Older versions kept shutdownd's switch under "services".
func TestLegacyServicesBecomeFeatures(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"enabled":true,"mode":"split","services":{"shutdownd":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := loadSettings(dir)
	if !s.Features["shutdownd"] || s.Services != nil {
		t.Fatalf("not carried over: %+v", s)
	}
	if err := saveSettings(dir, s); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "settings.json")); strings.Contains(string(b), `"services"`) {
		t.Fatalf("saved the old key: %s", b)
	}
}

func TestDefaultFeatures(t *testing.T) {
	if on := enabledFeatures([]string{"shutdownd"}, nil); !on["shutdownd"] {
		t.Fatal("default not on")
	}
	if on := enabledFeatures([]string{"shutdownd"}, map[string]bool{"shutdownd": false}); on["shutdownd"] {
		t.Fatal("switching a default off did not stick")
	}
}
