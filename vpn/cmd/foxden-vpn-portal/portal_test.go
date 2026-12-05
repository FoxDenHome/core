package main

import (
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FoxDenHome/core/vpn/internal/fastly"
	"github.com/FoxDenHome/core/vpn/internal/provision"
	"github.com/FoxDenHome/core/vpn/internal/registry/registrytest"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// fakeFastly implements the few dictionary endpoints the portal uses.
type fakeFastly struct {
	mu    sync.Mutex
	items map[string]string
}

func (f *fakeFastly) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/details"):
		_, _ = w.Write([]byte(`{"id": "svc", "active_version": {"number": 3, "active": true}}`))
	case strings.Contains(p, "/version/3/dictionary/vpn_peers"):
		_, _ = w.Write([]byte(`{"id": "dict1"}`))
	case strings.HasSuffix(p, "/dictionary/dict1/items"):
		var out []map[string]string
		for k, v := range f.items {
			out = append(out, map[string]string{"item_key": k, "item_value": v})
		}
		_ = json.NewEncoder(w).Encode(out)
	case strings.Contains(p, "/dictionary/dict1/item/"):
		key, _ := url.PathUnescape(strings.SplitN(r.URL.EscapedPath(), "/item/", 2)[1])
		switch r.Method {
		case http.MethodPut:
			_ = r.ParseForm()
			f.items[key] = r.PostForm.Get("item_value")
		case http.MethodDelete:
			delete(f.items, key)
		}
		_, _ = w.Write([]byte(`{}`))
	default:
		http.NotFound(w, r)
	}
}

type harness struct {
	t       *testing.T
	p       *portal
	srv     *httptest.Server
	primary *registrytest.Console
	cdn     *fakeFastly
}

func newHarness(t *testing.T) *harness {
	h := &harness{t: t, primary: registrytest.New(), cdn: &fakeFastly{items: map[string]string{}}}
	fastlySrv := httptest.NewServer(h.cdn)
	t.Cleanup(fastlySrv.Close)

	cfg := defaultConfig()
	cfg.Fastly.ServiceID = "svc"
	h.p = &portal{
		cfg:     cfg,
		cookies: &signer{key: []byte("test")},
		dict:    &fastly.Dictionary{BaseURL: fastlySrv.URL, ServiceID: "svc", Name: "vpn_peers"},
		api:     h.primary,
		wgKey:   h.primary.ServerKey,
	}
	h.srv = httptest.NewServer(h.p.routes())
	t.Cleanup(h.srv.Close)
	return h
}

func (h *harness) client(user string) (*http.Client, string) {
	sess := session{User: user, Expires: time.Now().Add(time.Hour).Truncate(time.Second)}
	rec := httptest.NewRecorder()
	if err := h.p.cookies.set(rec, cookieSession, sess, time.Hour); err != nil {
		h.t.Fatal(err)
	}
	jar := &simpleJar{cookies: rec.Result().Cookies()}
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c, h.p.cookies.csrf(&sess)
}

type simpleJar struct{ cookies []*http.Cookie }

func (j *simpleJar) SetCookies(*url.URL, []*http.Cookie) {}
func (j *simpleJar) Cookies(*url.URL) []*http.Cookie     { return j.cookies }

func (h *harness) post(c *http.Client, path string, form url.Values) *http.Response {
	h.t.Helper()
	resp, err := c.PostForm(h.srv.URL+path, form)
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func flash(resp *http.Response) (string, string) {
	u, _ := url.Parse(resp.Header.Get("Location"))
	return u.Query().Get("msg"), u.Query().Get("err")
}

func (h *harness) blobFor(priv wgtypes.Key) *provision.Config {
	h.t.Helper()
	h.cdn.mu.Lock()
	v, ok := h.cdn.items["/vpn/peers/"+provision.BlobName(priv.PublicKey())]
	h.cdn.mu.Unlock()
	if !ok {
		return nil
	}
	blob, _ := base64.StdEncoding.DecodeString(v)
	cfg, err := provision.Open(blob, priv, h.primary.ServerKey.PublicKey())
	if err != nil {
		h.t.Fatalf("published blob does not open for its device: %v", err)
	}
	return cfg
}

func peerNames(r *registrytest.Console) []string {
	var out []string
	for _, p := range r.List {
		out = append(out, p.Name)
	}
	return out
}

func TestRegisterOverwriteDelete(t *testing.T) {
	h := newHarness(t)
	c, csrf := h.client("dori")
	dev1, _ := wgtypes.GeneratePrivateKey()

	resp := h.post(c, "/devices", url.Values{"csrf": {csrf}, "name": {"laptop"}, "pubkey": {dev1.PublicKey().String()}})
	if msg, errMsg := flash(resp); errMsg != "" || !strings.Contains(msg, "10.100.10.1, fd2c:f4cb:63be::a64:a01") || strings.Contains(msg, "could not be updated") {
		t.Fatalf("register: msg=%q err=%q", msg, errMsg)
	}
	cfg := h.blobFor(dev1)
	if cfg == nil || cfg.Name != "laptop@dori" || cfg.Addresses[0].String() != "10.100.10.1/32" {
		t.Fatalf("provisioning not published correctly: %+v", cfg)
	}

	// Reinstalled laptop: same name, new key, same address; old blob withdrawn.
	dev2, _ := wgtypes.GeneratePrivateKey()
	resp = h.post(c, "/devices", url.Values{"csrf": {csrf}, "name": {"laptop"}, "pubkey": {dev2.PublicKey().String()}})
	if _, errMsg := flash(resp); errMsg != "" {
		t.Fatal(errMsg)
	}
	if h.blobFor(dev1) != nil {
		t.Fatal("old key's provisioning is still published")
	}
	if rows := h.primary.List; len(rows) != 1 || rows[0].PublicKey != dev2.PublicKey().String() {
		t.Fatalf("gateway did not get the new key: %v", rows)
	}
	if cfg := h.blobFor(dev2); cfg == nil || cfg.Addresses[0].String() != "10.100.10.1/32" {
		t.Fatalf("overwrite did not keep the address: %+v", cfg)
	}

	// Another user can neither take the key nor see or delete the device.
	c2, csrf2 := h.client("wizzy")
	resp = h.post(c2, "/devices", url.Values{"csrf": {csrf2}, "name": {"laptop"}, "pubkey": {dev2.PublicKey().String()}})
	if _, errMsg := flash(resp); !strings.Contains(errMsg, "someone else") {
		t.Fatalf("key theft not rejected: %q", errMsg)
	}
	resp = h.post(c2, "/devices/delete", url.Values{"csrf": {csrf2}, "name": {"laptop"}})
	if _, errMsg := flash(resp); errMsg == "" {
		t.Fatal("deleting another user's device was allowed")
	}

	resp = h.post(c, "/devices/delete", url.Values{"csrf": {csrf}, "name": {"laptop"}})
	if _, errMsg := flash(resp); errMsg != "" {
		t.Fatal(errMsg)
	}
	if len(peerNames(h.primary)) != 0 || h.blobFor(dev2) != nil {
		t.Fatal("delete did not propagate")
	}
}

func TestRequiresSessionAndCSRF(t *testing.T) {
	h := newHarness(t)
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := anon.Get(h.srv.URL + "/?pubkey=abc")
	if err != nil {
		t.Fatal(err)
	}
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/login?next=") {
		t.Fatalf("anonymous index: %d %q", resp.StatusCode, loc)
	}
	if resp := h.post(anon, "/devices", url.Values{"name": {"x"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("anonymous post: %d", resp.StatusCode)
	}

	c, _ := h.client("dori")
	if resp := h.post(c, "/devices", url.Values{"csrf": {"forged"}, "name": {"x"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("forged csrf: %d", resp.StatusCode)
	}
	if len(peerNames(h.primary)) != 0 {
		t.Fatal("rejected request still changed the gateway")
	}
}

func TestIndexPrefillsFromTray(t *testing.T) {
	h := newHarness(t)
	c, _ := h.client("dori")
	key, _ := wgtypes.GeneratePrivateKey()
	resp, err := c.Get(h.srv.URL + "/?name=laptop&pubkey=" + url.QueryEscape(key.PublicKey().String()))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body strings.Builder
	buf := make([]byte, 1<<16)
	for {
		n, err := resp.Body.Read(buf)
		body.Write(buf[:n])
		if err != nil {
			break
		}
	}
	page := html.UnescapeString(body.String())
	if !strings.Contains(page, `value="laptop"`) || !strings.Contains(page, `value="`+key.PublicKey().String()+`"`) {
		t.Fatalf("form not prefilled: %s", page)
	}
}

func TestSyncStatus(t *testing.T) {
	h := newHarness(t)
	c, csrf := h.client("dori")
	dev, _ := wgtypes.GeneratePrivateKey()
	key := dev.PublicKey().String()

	if _, ok := h.p.peerStatus(key); ok {
		t.Fatal("status before any sync")
	}
	h.post(c, "/devices", url.Values{"csrf": {csrf}, "name": {"laptop"}, "pubkey": {key}})
	st, ok := h.p.peerStatus(key)
	if !ok || !st.OK() {
		t.Fatalf("status after register: %+v", st)
	}
	var names []string
	for _, ts := range st.Targets {
		names = append(names, ts.Target)
	}
	if strings.Join(names, ",") != "gateway,Fastly" {
		t.Fatalf("targets = %v", names)
	}

	// The CDN refuses writes: the new device's Fastly entry turns bad, and
	// the page says so.
	h.p.dict.BaseURL = "http://127.0.0.1:1"
	dev2, _ := wgtypes.GeneratePrivateKey()
	resp := h.post(c, "/devices", url.Values{"csrf": {csrf}, "name": {"phone"}, "pubkey": {dev2.PublicKey().String()}})
	if msg, _ := flash(resp); !strings.Contains(msg, "could not be updated yet") {
		t.Fatalf("register with the CDN down: %q", msg)
	}
	st, _ = h.p.peerStatus(dev2.PublicKey().String())
	if st.OK() || !st.Targets[0].OK || st.Targets[1].OK {
		t.Fatalf("status with the CDN down: %+v", st)
	}

	resp2, err := c.Get(h.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	body, _ := io.ReadAll(resp2.Body)
	page := html.UnescapeString(string(body))
	if !strings.Contains(page, "Sync status: something is wrong") || !strings.Contains(page, "source of truth") {
		t.Fatal("status icons not rendered")
	}
}

// Provisioning sealed with another key would not open on devices: nothing is
// published, and nothing already published is withdrawn.
func TestWrongServerKey(t *testing.T) {
	h := newHarness(t)
	h.cdn.items["/vpn/peers/keep"] = "x"
	h.p.wgKey, _ = wgtypes.GeneratePrivateKey()
	c, csrf := h.client("dori")
	dev, _ := wgtypes.GeneratePrivateKey()
	resp := h.post(c, "/devices", url.Values{"csrf": {csrf}, "name": {"laptop"}, "pubkey": {dev.PublicKey().String()}})
	if msg, errMsg := flash(resp); errMsg != "" || !strings.Contains(msg, "could not be updated yet") {
		t.Fatalf("register: msg=%q err=%q", msg, errMsg)
	}
	if len(h.cdn.items) != 1 || h.cdn.items["/vpn/peers/keep"] != "x" {
		t.Fatalf("dictionary changed: %v", h.cdn.items)
	}
	st, _ := h.p.peerStatus(dev.PublicKey().String())
	if st.OK() || !strings.Contains(st.Targets[1].Detail, "WG_VPN_PRIVATE_KEY is for") {
		t.Fatalf("status: %+v", st)
	}
}
