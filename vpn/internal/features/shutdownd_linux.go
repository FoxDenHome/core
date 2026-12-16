package features

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// shutdownd lets HomeAssistant shut this machine down, e.g. on power loss.
// It is FoxDenHome/shutdownd built into the daemon: the same protocol on the
// same port, so HomeAssistant cannot tell the difference. It listens on TCP
// 6666 with mTLS and only takes requests from the holder of server.pem;
// POST /shutdown schedules a poweroff in a minute, POST /abort cancels it.
type shutdownd struct {
	// dir holds cert.pem, this machine's shutdownd identity (key and
	// self-signed certificate), made on first start.
	dir  string
	sys  *System
	addr string
	// caller is the certificate of who may shut this machine down.
	caller []byte
}

// shutdowndServerCert is the public certificate of the machine allowed to
// trigger shutdowns (shutdownd's server.pem; CN=server, valid until 2034).
//
//go:embed shutdownd-server.pem
var shutdowndServerCert []byte

func newShutdownd(dir string, sys *System) *shutdownd {
	return &shutdownd{dir: dir, sys: sys, addr: ":6666", caller: shutdowndServerCert}
}

func (*shutdownd) Name() string { return "shutdownd" }

func (*shutdownd) Description() string {
	return "Lets HomeAssistant shut this machine down (UPS, power loss)"
}

// Where the standalone shutdownd was installed, by its install.sh or by older
// versions of this daemon (same paths).
const (
	legacyBin     = "/usr/bin/shutdownd"
	legacyUnit    = "/etc/systemd/system/shutdownd.service"
	legacyRunUnit = "/etc/systemd/system/shutdownd-run.service"
	legacyPolkit  = "/etc/polkit-1/rules.d/10-shutdownd.rules"
)

// legacyIdentities are where the standalone shutdownd kept its cert.pem:
// install.sh's, the NixOS module's, and where an impermanent NixOS host
// still has the module's after it is dropped (/var/lib/shutdownd is no
// longer mounted then). The first one found becomes this feature's, so
// HomeAssistant keeps trusting the machine.
var legacyIdentities = []string{
	"/etc/shutdownd/cert.pem",
	"/var/lib/shutdownd/cert.pem",
	"/nix/persist/system/var/lib/shutdownd/cert.pem",
}

func (s *shutdownd) migrateLegacy(ctx context.Context) bool {
	unit := s.sys.path(legacyUnit)
	if _, err := os.Lstat(unit); err != nil {
		return false
	}
	// A unit from the Nix store belongs to NixOS's own shutdownd module;
	// systemctl cannot disable it and the next rebuild would bring it back.
	if real, err := filepath.EvalSymlinks(unit); err != nil || strings.HasPrefix(real, s.sys.path("/nix/store")+"/") {
		return false
	}
	enabled, _ := s.sys.systemctl(ctx, "is-enabled", "shutdownd.service")
	active, _ := s.sys.systemctl(ctx, "is-active", "shutdownd.service")
	wasOn := strings.TrimSpace(enabled) == "enabled" || strings.TrimSpace(active) == "active"

	// Disabling may fail if the unit is broken; removal goes on regardless.
	if _, err := s.sys.systemctl(ctx, "disable", "--now", "shutdownd.service"); err != nil {
		log.Printf("shutdownd: disabling the old service: %v", err)
	}
	for _, p := range []string{legacyUnit, legacyRunUnit, legacyPolkit, legacyBin} {
		if err := s.sys.remove(p); err != nil {
			log.Printf("shutdownd: removing the old service: %v", err)
		}
	}
	if _, err := s.sys.systemctl(ctx, "daemon-reload"); err != nil {
		log.Printf("shutdownd: %v", err)
	}
	// /etc/shutdownd stays: it holds the identity until this feature has
	// taken it over, which happens when it first starts.
	log.Printf("shutdownd: replaced the old shutdownd.service (it was %s)", map[bool]string{true: "on", false: "off"}[wasOn])
	return wasOn
}

func (s *shutdownd) Run(ctx context.Context, ready func(string)) error {
	cert, err := s.identity()
	if err != nil {
		return err
	}
	callers := x509.NewCertPool()
	if !callers.AppendCertsFromPEM(s.caller) {
		return errors.New("no valid server.pem pinned in this build")
	}
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    callers,
		},
		ErrorLog: log.New(discard{}, "", 0), // scanners and failed handshakes
	}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	ready("listening on port " + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	err = srv.ServeTLS(ln, "", "")
	if ctx.Err() != nil {
		return nil
	}
	return err
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func (s *shutdownd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var args []string
	switch r.URL.Path {
	case "/shutdown":
		args = []string{"-P", "+1"}
	case "/abort":
		args = []string{"-c"}
	default:
		http.Error(w, "Path not mapped", http.StatusNotFound)
		return
	}
	who := r.RemoteAddr
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		who = r.TLS.PeerCertificates[0].Subject.CommonName + " at " + who
	}
	log.Printf("shutdownd: %s requested by %s", r.URL.Path[1:], who)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := s.sys.Run(ctx, "shutdown", args...); err != nil {
		log.Printf("shutdownd: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write([]byte("OK"))
}

// identity loads cert.pem, taking it over from a standalone shutdownd or
// making a new one the first time.
func (s *shutdownd) identity() (tls.Certificate, error) {
	p := s.sys.path(filepath.Join(s.dir, "cert.pem"))
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		pemData, err := s.legacyIdentity()
		if err != nil {
			return tls.Certificate{}, err
		}
		if pemData == nil {
			if pemData, err = newIdentity(); err != nil {
				return tls.Certificate{}, err
			}
			log.Printf("shutdownd: generated a new identity")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return tls.Certificate{}, err
		}
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, pemData, 0o600); err != nil {
			return tls.Certificate{}, err
		}
		if err := os.Rename(tmp, p); err != nil {
			return tls.Certificate{}, err
		}
	}
	cert, err := tls.LoadX509KeyPair(p, p)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("loading %s: %w", p, err)
	}
	return cert, nil
}

func (s *shutdownd) legacyIdentity() ([]byte, error) {
	for _, l := range legacyIdentities {
		b, err := os.ReadFile(s.sys.path(l))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if _, err := tls.X509KeyPair(b, b); err != nil {
			log.Printf("shutdownd: ignoring %s: %v", l, err)
			continue
		}
		log.Printf("shutdownd: took over the identity in %s", l)
		return b, nil
	}
	return nil, nil
}

// newIdentity makes a key and self-signed certificate like shutdownd does.
func newIdentity() ([]byte, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	return newCert(host, x509.ExtKeyUsageServerAuth)
}

// newCert makes a P-521 key and a self-signed certificate for it, as one PEM.
func newCert(cn string, usage x509.ExtKeyUsage) ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{Organization: []string{"ShutdownD"}, CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{usage},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	keyDer, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return append(out, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDer})...), nil
}
