// Package unifi is a minimal client for the UniFi Network app on the console
// (the gateway), local only: it logs in to the console itself
// (/api/auth/login) as a local admin and uses that session with the APIs the
// Network web UI uses, like unifi/unifisync/api.py. Never the integration API,
// which only takes API keys, and those need the console signed in to the cloud.
package unifi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type Config struct {
	// Host is the console, host[:port], e.g. router.foxden.network.
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"-"`
	Site     string `json:"site"` // default "default"
	// CertSHA256 pins the console's certificate (hex SHA-256 of the DER,
	// colons allowed) instead of verifying its chain.
	CertSHA256 string `json:"cert_sha256"`
}

// Network is the part of a networkconf the portal needs.
type Network struct {
	ID                 string `json:"_id"`
	Name               string `json:"name"`
	Purpose            string `json:"purpose"`
	Enabled            bool   `json:"enabled"`
	IPSubnet           string `json:"ip_subnet"`   // gateway/prefix, e.g. 10.2.0.1/16
	IPv6Subnet         string `json:"ipv6_subnet"` // gateway/prefix; static IPv6 only
	IPv6InterfaceType  string `json:"ipv6_interface_type"`
	VPNType            string `json:"vpn_type"`
	LocalPort          int    `json:"local_port"`
	WireGuardPublicKey string `json:"wireguard_public_key"`
}

// Peer is a WireGuard server's user (peer). Unknown fields the console
// returns are kept, so an update sends them back unchanged.
type Peer struct {
	ID            string   `json:"_id,omitempty"`
	Name          string   `json:"name"`
	PublicKey     string   `json:"public_key"`
	PresharedKey  string   `json:"preshared_key,omitempty"`
	InterfaceIP   string   `json:"interface_ip,omitempty"`
	InterfaceIPv6 string   `json:"interface_ipv6,omitempty"`
	AllowedIPs    []string `json:"allowed_ips"`
	NetworkID     string   `json:"network_id,omitempty"`

	Extra map[string]json.RawMessage `json:"-"`
}

var peerFields = []string{"_id", "name", "public_key", "preshared_key", "interface_ip", "interface_ipv6", "allowed_ips", "network_id"}

func (p *Peer) UnmarshalJSON(b []byte) error {
	type plain Peer
	if err := json.Unmarshal(b, (*plain)(p)); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	for _, f := range peerFields {
		delete(all, f)
	}
	p.Extra = all
	return nil
}

func (p Peer) MarshalJSON() ([]byte, error) {
	type plain Peer
	b, err := json.Marshal(plain(p))
	if err != nil || len(p.Extra) == 0 {
		return b, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	for k, v := range p.Extra {
		if _, ok := all[k]; !ok {
			all[k] = v
		}
	}
	return json.Marshal(all)
}

type Client struct {
	cfg  Config
	http *http.Client

	mu   sync.Mutex
	auth http.Header // Cookie and X-CSRF-Token; nil: not logged in
}

func New(cfg Config) (*Client, error) {
	if cfg.Site == "" {
		cfg.Site = "default"
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.CertSHA256 != "" {
		pin, err := hex.DecodeString(strings.ReplaceAll(strings.TrimSpace(cfg.CertSHA256), ":", ""))
		if err != nil || len(pin) != sha256.Size {
			return nil, errors.New("cert_sha256 is not a SHA-256 fingerprint")
		}
		tr.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true, // the pin below replaces chain verification
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 {
					return errors.New("no certificate")
				}
				if sum := sha256.Sum256(raw[0]); !bytes.Equal(sum[:], pin) {
					return fmt.Errorf("%s certificate does not match cert_sha256", cfg.Host)
				}
				return nil
			},
		}
	}
	return &Client{cfg: cfg, http: &http.Client{Transport: tr, Timeout: 30 * time.Second}}, nil
}

// Error is an HTTP error from the console.
type Error struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *Error) Error() string {
	return fmt.Sprintf("unifi: %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

func (c *Client) send(ctx context.Context, method, path string, body any, auth http.Header) (*http.Response, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+c.cfg.Host+path, rd)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "foxden-vpn-portal")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range auth {
		req.Header[k] = v
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("unifi: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	return res, b, err
}

func (c *Client) login(ctx context.Context) (http.Header, error) {
	res, _, err := c.send(ctx, http.MethodPost, "/api/auth/login",
		map[string]any{"username": c.cfg.Username, "password": c.cfg.Password, "remember": false}, nil)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 400 {
		return nil, fmt.Errorf("unifi: login as %s failed: HTTP %d", c.cfg.Username, res.StatusCode)
	}
	auth := http.Header{}
	for _, ck := range res.Cookies() {
		if ck.Name == "TOKEN" {
			auth.Set("Cookie", "TOKEN="+ck.Value)
		}
	}
	if auth.Get("Cookie") == "" {
		return nil, errors.New("unifi: login returned no TOKEN cookie")
	}
	if csrf := firstNonEmpty(res.Header.Get("X-Updated-CSRF-Token"), res.Header.Get("X-CSRF-Token")); csrf != "" {
		auth.Set("X-CSRF-Token", csrf)
	}
	return auth, nil
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// request sends with the session, logging in first or again once it expired.
func (c *Client) request(ctx context.Context, method, path string, body, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for attempt := 0; ; attempt++ {
		if c.auth == nil {
			auth, err := c.login(ctx)
			if err != nil {
				return err
			}
			c.auth = auth
		}
		res, b, err := c.send(ctx, method, path, body, c.auth)
		if err != nil {
			return err
		}
		if res.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.auth = nil
			continue
		}
		// UniFi OS rotates the CSRF token; writes need the latest.
		if csrf := res.Header.Get("X-Updated-CSRF-Token"); csrf != "" {
			c.auth.Set("X-CSRF-Token", csrf)
		}
		if res.StatusCode >= 400 {
			text := string(b)
			if len(text) > 500 {
				text = text[:500]
			}
			return &Error{Method: method, Path: path, Status: res.StatusCode, Body: text}
		}
		if out == nil || len(b) == 0 {
			return nil
		}
		return json.Unmarshal(b, out)
	}
}

func (c *Client) classicPath(endpoint string) string {
	return "/proxy/network/api/s/" + c.cfg.Site + "/" + endpoint
}

func (c *Client) v2Path(endpoint string) string {
	return "/proxy/network/v2/api/site/" + c.cfg.Site + "/" + endpoint
}

func (c *Client) Networks(ctx context.Context) ([]Network, error) {
	var res struct {
		Meta struct {
			RC  string `json:"rc"`
			Msg string `json:"msg"`
		} `json:"meta"`
		Data []Network `json:"data"`
	}
	if err := c.request(ctx, http.MethodGet, c.classicPath("rest/networkconf"), nil, &res); err != nil {
		return nil, err
	}
	if res.Meta.RC != "" && res.Meta.RC != "ok" {
		return nil, fmt.Errorf("unifi: networkconf: %s", res.Meta.Msg)
	}
	return res.Data, nil
}

func (c *Client) Peers(ctx context.Context, networkID string) ([]Peer, error) {
	var out []Peer
	err := c.request(ctx, http.MethodGet, c.v2Path("wireguard/"+networkID+"/users"), nil, &out)
	return out, err
}

func (c *Client) AddPeer(ctx context.Context, networkID string, p Peer) error {
	p.NetworkID = networkID
	return c.request(ctx, http.MethodPost, c.v2Path("wireguard/"+networkID+"/users/batch"), []Peer{p}, nil)
}

func (c *Client) UpdatePeer(ctx context.Context, networkID string, p Peer) error {
	p.NetworkID = networkID
	return c.request(ctx, http.MethodPut, c.v2Path("wireguard/"+networkID+"/users/batch"), []Peer{p}, nil)
}

func (c *Client) RemovePeer(ctx context.Context, networkID, id string) error {
	return c.request(ctx, http.MethodPost, c.v2Path("wireguard/"+networkID+"/users/batch_delete"), []string{id}, nil)
}
