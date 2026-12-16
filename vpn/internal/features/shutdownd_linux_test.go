package features

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSystem is a scratch root with recorded commands instead of real ones.
type fakeSystem struct {
	*System
	mu      sync.Mutex
	cmds    []string
	enabled string // what systemctl is-enabled says
}

func newFakeSystem(t *testing.T) *fakeSystem {
	f := &fakeSystem{enabled: "disabled"}
	f.System = &System{
		Root: t.TempDir(),
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			cmd := name + " " + strings.Join(args, " ")
			f.mu.Lock()
			defer f.mu.Unlock()
			f.cmds = append(f.cmds, cmd)
			switch cmd {
			case "systemctl is-enabled shutdownd.service":
				return f.enabled + "\n", nil
			case "systemctl is-active shutdownd.service":
				return "inactive\n", fmt.Errorf("exit status 3")
			}
			return "", nil
		},
	}
	return f
}

func (f *fakeSystem) ran(cmd string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.cmds {
		if c == cmd {
			return true
		}
	}
	return false
}

func (f *fakeSystem) write(t *testing.T, p string, data []byte) {
	t.Helper()
	full := f.path(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func installLegacy(t *testing.T, sys *fakeSystem) {
	for _, p := range []string{legacyBin, legacyUnit, legacyRunUnit, legacyPolkit} {
		sys.write(t, p, []byte("old"))
	}
}

func TestMigrateLegacyOn(t *testing.T) {
	sys := newFakeSystem(t)
	installLegacy(t, sys)
	sys.enabled = "enabled"
	if !newShutdownd("/var/lib/foxden-vpn/shutdownd", sys.System).migrateLegacy(context.Background()) {
		t.Fatal("an enabled old service was not reported as on")
	}
	if !sys.ran("systemctl disable --now shutdownd.service") || !sys.ran("systemctl daemon-reload") {
		t.Fatalf("old service not disabled: %v", sys.cmds)
	}
	for _, p := range []string{legacyBin, legacyUnit, legacyRunUnit, legacyPolkit} {
		if sys.exists(p) {
			t.Fatalf("%s left behind", p)
		}
	}
}

func TestMigrateLegacyOff(t *testing.T) {
	sys := newFakeSystem(t)
	installLegacy(t, sys)
	if newShutdownd("/var/lib/foxden-vpn/shutdownd", sys.System).migrateLegacy(context.Background()) {
		t.Fatal("a disabled old service was reported as on")
	}
	if sys.exists(legacyUnit) {
		t.Fatal("disabled old service left behind")
	}
}

func TestMigrateLegacyNone(t *testing.T) {
	sys := newFakeSystem(t)
	if newShutdownd("/var/lib/foxden-vpn/shutdownd", sys.System).migrateLegacy(context.Background()) || len(sys.cmds) != 0 {
		t.Fatalf("no old service, yet: %v", sys.cmds)
	}
}

func TestMigrateLegacySkipsNixOS(t *testing.T) {
	sys := newFakeSystem(t)
	sys.enabled = "enabled"
	sys.write(t, "/nix/store/abc-unit-shutdownd.service/shutdownd.service", []byte("nix"))
	_ = os.MkdirAll(filepath.Dir(sys.path(legacyUnit)), 0o755)
	if err := os.Symlink(sys.path("/nix/store/abc-unit-shutdownd.service/shutdownd.service"), sys.path(legacyUnit)); err != nil {
		t.Fatal(err)
	}
	if newShutdownd("/var/lib/foxden-vpn/shutdownd", sys.System).migrateLegacy(context.Background()) || len(sys.cmds) != 0 {
		t.Fatalf("touched NixOS's own shutdownd: %v", sys.cmds)
	}
}

// pki makes a caller certificate (what HomeAssistant holds) and a stranger's.
func pki(t *testing.T) (callerPEM []byte, caller, stranger tls.Certificate) {
	t.Helper()
	load := func() ([]byte, tls.Certificate) {
		b, err := newCert("server", x509.ExtKeyUsageClientAuth)
		if err != nil {
			t.Fatal(err)
		}
		c, err := tls.X509KeyPair(b, b)
		if err != nil {
			t.Fatal(err)
		}
		return b, c
	}
	callerPEM, caller = load()
	_, stranger = load()
	return callerPEM[:bytes.Index(callerPEM, []byte("-----BEGIN EC"))], caller, stranger
}

func startShutdownd(t *testing.T, s *shutdownd) (addr string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, func(d string) { ready <- d }) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	select {
	case d := <-ready:
		return "127.0.0.1:" + strings.TrimPrefix(d, "listening on port ")
	case err := <-done:
		t.Fatalf("Run: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("not ready")
	}
	return ""
}

// client pins the server's certificate, which (like shutdownd's own) has
// no SAN to verify a name against.
func client(t *testing.T, s *shutdownd, cert *tls.Certificate) *http.Client {
	identity, err := tls.LoadX509KeyPair(s.sys.path(filepath.Join(s.dir, "cert.pem")), s.sys.path(filepath.Join(s.dir, "cert.pem")))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &tls.Config{
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 || !bytes.Equal(raw[0], identity.Certificate[0]) {
				return fmt.Errorf("not the server's certificate")
			}
			return nil
		},
	}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}, Timeout: 5 * time.Second}
}

func TestShutdowndServes(t *testing.T) {
	sys := newFakeSystem(t)
	callerPEM, caller, stranger := pki(t)
	s := &shutdownd{dir: "/state/shutdownd", sys: sys.System, addr: "127.0.0.1:0", caller: callerPEM}
	addr := startShutdownd(t, s)

	if fi, err := os.Stat(sys.path("/state/shutdownd/cert.pem")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("identity: %v %v", fi, err)
	}

	c := client(t, s, &caller)
	post := func(c *http.Client, path string) (int, error) {
		resp, err := c.Post("https://"+addr+path, "text/plain", nil)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode, nil
	}
	if code, err := post(c, "/shutdown"); err != nil || code != 200 || !sys.ran("shutdown -P +1") {
		t.Fatalf("shutdown: %d %v %v", code, err, sys.cmds)
	}
	if code, err := post(c, "/abort"); err != nil || code != 200 || !sys.ran("shutdown -c") {
		t.Fatalf("abort: %d %v %v", code, err, sys.cmds)
	}
	if code, _ := post(c, "/reboot"); code != 404 {
		t.Fatalf("unknown path: %d", code)
	}
	if resp, err := c.Get("https://" + addr + "/shutdown"); err != nil || resp.StatusCode != 405 {
		t.Fatalf("GET: %v %v", resp, err)
	}

	n := len(sys.cmds)
	for name, cert := range map[string]*tls.Certificate{"no client cert": nil, "stranger": &stranger} {
		if _, err := post(client(t, s, cert), "/shutdown"); err == nil {
			t.Fatalf("%s was let in", name)
		}
	}
	if len(sys.cmds) != n {
		t.Fatalf("unauthenticated request ran: %v", sys.cmds[n:])
	}
}

func TestShutdowndTakesOverIdentity(t *testing.T) {
	sys := newFakeSystem(t)
	old, err := newIdentity()
	if err != nil {
		t.Fatal(err)
	}
	sys.write(t, "/etc/shutdownd/cert.pem", old)
	callerPEM, _, _ := pki(t)
	s := &shutdownd{dir: "/state/shutdownd", sys: sys.System, addr: "127.0.0.1:0", caller: callerPEM}
	startShutdownd(t, s)
	got, err := os.ReadFile(sys.path("/state/shutdownd/cert.pem"))
	if err != nil || !bytes.Equal(got, old) {
		t.Fatal("the old identity was not taken over")
	}
}

func TestPinnedServerCert(t *testing.T) {
	if !x509.NewCertPool().AppendCertsFromPEM(shutdowndServerCert) {
		t.Fatal("shutdownd-server.pem holds no certificate")
	}
}
