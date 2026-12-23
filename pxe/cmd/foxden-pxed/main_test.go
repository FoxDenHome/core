package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/FoxDenHome/core/pxe/internal/store"
)

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w.Code, w.Body.String()
}

// deploy.sh changes the image by pointing the symlink elsewhere
func TestImageSwap(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(dir, id), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id, "boot.ipxe"), []byte(id), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	current := filepath.Join(dir, "current")
	h := handler(store.Dir(current))
	if code, _ := get(t, h, "/boot.ipxe"); code != http.StatusNotFound {
		t.Errorf("no image yet: %d", code)
	}
	for _, id := range []string{"a", "b"} {
		_ = os.Remove(current)
		if err := os.Symlink(id, current); err != nil {
			t.Fatal(err)
		}
		if code, body := get(t, h, "/boot.ipxe"); code != http.StatusOK || body != id {
			t.Errorf("%d %q, want %q", code, body, id)
		}
	}
	for _, path := range []string{"/", "/missing", "/%2e%2e%2fa%2fboot.ipxe"} {
		if code, _ := get(t, h, path); code != http.StatusNotFound {
			t.Errorf("%s: %d", path, code)
		}
	}
}
