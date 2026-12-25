package market

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// robot is a fake of the webservice. Answers that start with a digit have another status than 200.
type robot struct {
	routes map[string]string
	sent   map[string]url.Values
	calls  int
}

func (r *robot) start(t *testing.T) *Hetzner {
	t.Helper()
	r.sent = map[string]url.Values{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.calls++
		if u, p, _ := req.BasicAuth(); u != "#ws+me" || p != "secret" {
			http.Error(w, `{"error":{"status":401,"code":"UNAUTHORIZED"}}`, http.StatusUnauthorized)
			return
		}
		route := req.Method + " " + req.URL.Path
		if req.Method == http.MethodPost {
			_ = req.ParseForm()
			r.sent[route] = req.PostForm
		}
		switch body := r.routes[route]; {
		case body == "":
			http.Error(w, `{"error":{"status":404,"code":"NOT_FOUND","message":"nothing"}}`, http.StatusNotFound)
		case strings.HasPrefix(body, "403 "):
			http.Error(w, body[4:], http.StatusForbidden)
		case strings.HasPrefix(body, "409 "):
			http.Error(w, body[4:], http.StatusConflict)
		default:
			_, _ = io.WriteString(w, body)
		}
	}))
	t.Cleanup(srv.Close)
	h := NewHetzner("#ws+me", "secret")
	h.base = srv.URL
	return h
}

const ipv4Addon = `"orderable_addons":[{"id":"primary_ipv4","prices":[
	{"location":"FSN1","price":{"gross":"1.7000","hourly_gross":"0.0027"},"price_setup":{"gross":"0.0000"}},
	{"location":"HEL1","price":{"gross":"1.7000","hourly_gross":"0.0027"},"price_setup":{"gross":"0.0000"}}]}]`

func TestHetznerOffers(t *testing.T) {
	r := &robot{routes: map[string]string{
		"GET /order/currency": `{"currency":"EUR"}`,
		"GET /order/server_market/product": `[
			{"product":{"id":276112,"name":"SB34","description":["Intel Core i7-6700"],"dist":["Rescue system"],"cpu":"Intel Core i7-6700","memory_size":64,"hdd_size":512,"hdd_count":2,"datacenter":"FSN1-DC5","price":"70.0","price_hourly":"0.11","price_vat":"83.3","price_hourly_vat":"0.1300","price_setup_vat":"0.0000",` + ipv4Addon + `}},
			{"product":{"id":2,"dist":["Rescue system"],"cpu":"Intel Core i7-6700","datacenter":"FSN1-DC5","price_hourly_vat":null,"price_setup_vat":"0.0000",` + ipv4Addon + `}}]`,
		"GET /order/server/product": `[{"product":{"id":"AX42","name":"AX42","description":["AMD Ryzen™ 7 PRO 8700GE","64 GB DDR5 ECC RAM","2 x 512 GB NVMe SSD"],"dist":["Rescue system"],"prices":[
			{"location":"FSN1","price":{"gross":"60","hourly_gross":"0.1"},"price_setup":{"gross":"39.0000"}},
			{"location":"HEL1","price":{"gross":"60","hourly_gross":"0.1"},"price_setup":{"gross":"0.0000"}}],` + ipv4Addon + `}}]`,
	}}
	offers, err := r.start(t).Offers(context.Background())
	if err != nil || len(offers) != 2 { // not the one without a price by the hour, nor the one with a setup fee
		t.Fatalf("%+v %v", offers, err)
	}
	a, s := offers[0], offers[1]
	if a.ID != "hetzner/auction-276112/fsn1" || a.Threads != 8 || a.DiskGB != 1024 || a.MemoryGB != 64 || a.PriceHourly < 0.1326 || a.PriceHourly > 0.1328 || a.Kind != "bare-metal" {
		t.Errorf("%+v", a)
	}
	if s.ID != "hetzner/AX42/hel1" || s.Threads != 16 || s.DiskGB != 1024 || s.MemoryGB != 64 {
		t.Errorf("%+v", s)
	}
}

func TestThreads(t *testing.T) {
	for name, want := range map[string]int{
		"Intel® Core™ i7-6700 Quad-Core Skylake": 8, "Intel Xeon E5-1650V3": 12, "Intel Xeon E5-1650 v3": 12,
		"Intel XEON E-2276G": 12, "AMD EPYC 7502P": 64, "AMD Ryzen 7 PRO 1700X": 16, "something new": 0,
	} {
		if got := threadsOf(name); got != want {
			t.Errorf("%s: %d", name, got)
		}
	}
}

func TestHetznerOrder(t *testing.T) {
	ctx := context.Background()
	order := func(status, server string) string {
		return `{"transaction":{"id":"B1","status":"` + status + `",` + server + `,"authorized_key":[{"key":{"name":"foxcompute-r-1","fingerprint":"aa"}}],"host_key":[{"key":{"type":"ED25519","fingerprint":"c1:e4"}}]}}`
	}
	waiting, ready := order("in process", `"server_number":null,"server_ip":null`), order("ready", `"server_number":7,"server_ip":"192.0.2.7"`)
	r := &robot{routes: map[string]string{
		"POST /key":                             `409 {"error":{"status":409,"code":"KEY_ALREADY_EXISTS"}}`,
		"POST /order/server_market/transaction": waiting,
	}}
	h := r.start(t)
	spec := Spec{RequestID: "r-1", Name: "x", Secret: "s", Offer: Offer{Plan: "auction-276112", Location: "fsn1"}}
	s, err := h.Create(ctx, spec)
	if err != nil || !s.Ordered || s.IPv4 != "" || s.RequestID != "r-1" {
		t.Fatalf("%+v %v", s, err)
	}
	sent := r.sent["POST /order/server_market/transaction"]
	if sent.Get("product_id") != "276112" || sent.Get("addon[]") != "primary_ipv4" || len(sent.Get("authorized_key[]")) != 47 || sent.Has("comment") || sent.Has("location") {
		t.Errorf("%v", sent)
	}

	r.routes["GET /order/server_market/transaction"] = "[" + waiting + "]"
	if l, err := h.Servers(ctx); err != nil || len(l) != 1 || !l[0].Ordered {
		t.Errorf("%+v %v", l, err)
	}
	var refused *Refused
	if _, err := h.Create(ctx, spec); err == nil || errors.As(err, &refused) {
		t.Errorf("ordered twice, or gave up on what is ordered: %v", err)
	}
	if err := h.Delete(ctx, s); err == nil {
		t.Error("forgot an order")
	}

	// Handed over: gets its label. Others' servers are left alone.
	r.routes["GET /order/server_market/transaction"] = "[" + ready + "]"
	r.routes["GET /server"] = `[{"server":{"server_number":7,"server_name":"","server_ip":"192.0.2.7","status":"ready"}},{"server":{"server_number":8,"server_name":"mine","status":"ready"}}]`
	r.routes["POST /server/7"] = `{}`
	l, err := h.Servers(ctx)
	if err != nil || len(l) != 1 || l[0].ID != "7" || l[0].IPv4 != "192.0.2.7" || l[0].Ordered || l[0].HostKeys["ED25519"] != "c1:e4" {
		t.Errorf("%+v %v", l, err)
	}
	if n := r.sent["POST /server/7"].Get("server_name"); n != "foxcompute-r-1" {
		t.Error(n)
	}
	// Orders are only listed for 30 days
	delete(r.routes, "GET /order/server_market/transaction")
	r.routes["GET /server"] = `[{"server":{"server_number":7,"server_name":"foxcompute-r-1","server_ip":"192.0.2.7","status":"ready"}}]`
	if l, err := h.Servers(ctx); err != nil || len(l) != 1 || l[0].RequestID != "r-1" {
		t.Errorf("%+v %v", l, err)
	}

	r.routes["POST /server/7/cancellation"] = `409 {"error":{"status":409,"code":"CONFLICT"}}`
	if err := h.Delete(ctx, l[0]); err == nil {
		t.Error("says it's canceled when it isn't")
	}
	r.routes["POST /server/7/cancellation"] = `{"cancellation":{"cancelled":true}}`
	if err := h.Delete(ctx, l[0]); err != nil || r.sent["POST /server/7/cancellation"].Get("cancellation_date") != "now" {
		t.Error(err, r.sent)
	}
	r.routes["GET /server"] = `[{"server":{"server_number":7,"server_name":"foxcompute-r-1","cancelled":true}}]`
	if l, err := h.Servers(ctx); err != nil || len(l) != 0 {
		t.Errorf("%+v %v", l, err)
	}

	r.routes["GET /order/server_market/transaction"] = "[" + order("cancelled", `"server_number":null,"server_ip":null`) + "]"
	if _, err := h.Create(ctx, spec); !errors.As(err, &refused) {
		t.Errorf("a canceled order: %v", err)
	}
	r.routes["GET /order/server_market/transaction"] = `403 {"error":{"status":403,"code":"RATE_LIMIT_EXCEEDED"}}`
	if _, err := h.Create(ctx, spec); !errors.As(err, &refused) || refused.Status != 429 {
		t.Errorf("rate limit: %v", err)
	}
}

func TestHetznerWrongPassword(t *testing.T) {
	r := &robot{}
	h := r.start(t)
	h.password = "wrong"
	for range 5 {
		if _, err := h.Offers(context.Background()); err == nil {
			t.Error("worked")
		}
	}
	if r.calls != 1 {
		t.Errorf("%d tries, and three get our address blocked", r.calls)
	}
}

func TestRunSSH(t *testing.T) {
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	client, err := setupKey("s")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if fingerprint(k) != fingerprint(client.PublicKey()) {
			return nil, errors.New("no")
		}
		return &ssh.Permissions{}, nil
	}}
	cfg.AddHostKey(host)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	got := make(chan string, 1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, chans, reqs, err := ssh.NewServerConn(c, cfg)
			if err != nil {
				continue
			}
			go ssh.DiscardRequests(reqs)
			ch, chReqs, _ := (<-chans).Accept()
			_ = (<-chReqs).Reply(true, nil)
			b, _ := io.ReadAll(ch)
			got <- string(b)
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
			_ = ch.Close()
		}
	}()
	addr, ctx := l.Addr().String(), context.Background()
	sha256 := ssh.FingerprintSHA256(host.PublicKey())
	for _, print := range []string{fingerprint(host.PublicKey()), sha256, strings.TrimPrefix(sha256, "SHA256:")} {
		if err := runSSHAt(ctx, addr, map[string]string{"ED25519": print}, "s", "echo hi"); err != nil {
			t.Errorf("%s: %v", print, err)
		} else if s := <-got; s != "echo hi" {
			t.Errorf("%s: ran %q", print, s)
		}
	}
	for _, keys := range []map[string]string{nil, {"ED25519": fingerprint(client.PublicKey())}} {
		if err := runSSHAt(ctx, addr, keys, "s", "echo hi"); err == nil {
			t.Error("gave the script to an unknown host")
		}
	}
}

func TestRescueScript(t *testing.T) {
	s := rescueScript(Spec{Name: "box", UserData: "echo 'it''s' @KEYS@", SSHKeys: []string{"ssh-ed25519 AAAA it's me"}})
	if strings.Contains(s, "it's me") || strings.Contains(s, "@USERDATA@") || strings.Contains(s, "@KEYS@") || !strings.Contains(s, "HOSTNAME box") {
		t.Error(s)
	}
	file := filepath.Join(t.TempDir(), "s")
	if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	if out, err := exec.Command(bash, "-n", file).CombinedOutput(); err != nil {
		t.Errorf("%v: %s", err, out)
	}
}
