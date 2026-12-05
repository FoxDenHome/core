package unifi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeConsole is UniFi OS' login and the WireGuard user endpoints.
type fakeConsole struct {
	mu     sync.Mutex
	logins int
	token  string
	csrf   string
	writes []string
}

func (f *fakeConsole) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/api/auth/login" {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["username"] != "vpn-portal" || body["password"] != "pw" {
			http.Error(w, "nope", http.StatusUnauthorized)
			return
		}
		f.logins++
		f.token = "t" + string(rune('0'+f.logins))
		f.csrf = "c0"
		http.SetCookie(w, &http.Cookie{Name: "TOKEN", Value: f.token})
		w.Header().Set("X-CSRF-Token", f.csrf)
		return
	}
	if ck, err := r.Cookie("TOKEN"); err != nil || ck.Value != f.token {
		http.Error(w, "expired", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		if r.Header.Get("X-CSRF-Token") != f.csrf {
			http.Error(w, "csrf", http.StatusForbidden)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.writes = append(f.writes, r.Method+" "+r.URL.Path+" "+string(b))
	}
	// Every response rotates the token.
	f.csrf += "+"
	w.Header().Set("X-Updated-CSRF-Token", f.csrf)
	switch {
	case r.URL.Path == "/proxy/network/api/s/default/rest/networkconf":
		_, _ = w.Write([]byte(`{"meta": {"rc": "ok"}, "data": [{"_id": "n1", "name": "wg-vpn", "vpn_type": "wireguard-server", "local_port": 13231}]}`))
	case r.URL.Path == "/proxy/network/v2/api/site/default/wireguard/n1/users" && r.Method == http.MethodGet:
		_, _ = w.Write([]byte(`[{"_id": "p1", "name": "a@b", "public_key": "k", "interface_ip": "10.100.10.1", "allowed_ips": [], "network_id": "n1", "site_id": "s"}]`))
	case strings.HasPrefix(r.URL.Path, "/proxy/network/v2/api/site/default/wireguard/n1/users/"):
		_, _ = w.Write([]byte(`[]`))
	default:
		http.NotFound(w, r)
	}
}

func newTest(t *testing.T) (*fakeConsole, *Client) {
	t.Helper()
	f := &fakeConsole{}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	sum := sha256.Sum256(srv.Certificate().Raw)
	c, err := New(Config{
		Host: strings.TrimPrefix(srv.URL, "https://"), Username: "vpn-portal", Password: "pw",
		CertSHA256: hex.EncodeToString(sum[:]),
	})
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func TestPeersRoundTrip(t *testing.T) {
	f, c := newTest(t)
	ctx := context.Background()
	nets, err := c.Networks(ctx)
	if err != nil || len(nets) != 1 || nets[0].LocalPort != 13231 {
		t.Fatalf("networks: %+v, %v", nets, err)
	}
	peers, err := c.Peers(ctx, "n1")
	if err != nil || len(peers) != 1 || peers[0].InterfaceIP != "10.100.10.1" {
		t.Fatalf("peers: %+v, %v", peers, err)
	}
	p := peers[0]
	p.PublicKey = "k2"
	// Writes carry the rotated CSRF token, and fields this client does not
	// know (site_id) go back as they came.
	if err := c.UpdatePeer(ctx, "n1", p); err != nil {
		t.Fatal(err)
	}
	if err := c.RemovePeer(ctx, "n1", "p1"); err != nil {
		t.Fatal(err)
	}
	if len(f.writes) != 2 || !strings.Contains(f.writes[0], `"public_key":"k2"`) || !strings.Contains(f.writes[0], `"site_id":"s"`) ||
		!strings.HasSuffix(f.writes[1], `users/batch_delete ["p1"]`) {
		t.Fatalf("writes: %v", f.writes)
	}
	if f.logins != 1 {
		t.Fatalf("logins = %d", f.logins)
	}
}

func TestRelogin(t *testing.T) {
	f, c := newTest(t)
	ctx := context.Background()
	if _, err := c.Networks(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.token = "expired"
	f.mu.Unlock()
	if err := c.AddPeer(ctx, "n1", Peer{Name: "x@y", PublicKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if f.logins != 2 || !strings.Contains(f.writes[0], `"network_id":"n1"`) {
		t.Fatalf("logins = %d, writes = %v", f.logins, f.writes)
	}
}

func TestPinMismatch(t *testing.T) {
	f := &fakeConsole{}
	srv := httptest.NewTLSServer(f)
	defer srv.Close()
	c, err := New(Config{Host: strings.TrimPrefix(srv.URL, "https://"), Username: "vpn-portal", Password: "pw", CertSHA256: strings.Repeat("00", 32)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Networks(context.Background()); err == nil || !strings.Contains(err.Error(), "cert_sha256") {
		t.Fatalf("pin mismatch: %v", err)
	}
}
