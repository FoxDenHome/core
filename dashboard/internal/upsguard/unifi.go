package upsguard

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// UniFi OS's own UPS shutdown (undocumented, read from unifi-core 6.0.19): a
// "coordinator" console, which has a UniFi UPS adopted, pairs with others and
// tells them to power off. We are the coordinator here. Pairing takes the
// console owner's login once and leaves it a token; every later call proves
// knowledge of the token with a TOTP.
const (
	pathPair     = "/api/ups/peer/pair"
	pathUnpair   = "/api/ups/peer/unpair"
	pathPing     = "/api/ups/peer/ping"
	pathShutdown = "/api/ups/peer/shutdown"

	challengeHeader = "X-UPS-Challenge"
	challengeDigits = 10
	challengePeriod = 30
)

// ErrNotPaired is what a console answers when it doesn't know our token.
var ErrNotPaired = errors.New("not paired")

// Console is a UniFi OS console to power off.
type Console struct {
	Name string `json:"name"`
	// URL is its base URL, whose host name its certificate is valid for.
	URL string `json:"url"`
	// Address is the host:port to connect to, so that DNS isn't needed.
	Address string `json:"address"`
	// TokenEnv names the environment variable with the pairing token.
	TokenEnv string `json:"token_env"`
	// OnBattery is how long the UPS may run on battery (0: no limit).
	OnBattery Duration `json:"on_battery"`
	// Runtime is the estimated runtime left at which to shut down.
	Runtime Duration `json:"runtime"`
	// Outlet is what to cycle to turn it back on, if anything (Restorer).
	Outlet *Outlet `json:"outlet"`

	Token string `json:"-"`
}

// NormalizeMAC gives the form consoles compare and sign: 12 upper case digits.
func NormalizeMAC(mac string) (string, error) {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return "", fmt.Errorf("invalid MAC address %q", mac)
	}
	return fmt.Sprintf("%X", []byte(hw)), nil
}

func totp(secret []byte, at time.Time, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(at.Unix()/challengePeriod))
	mac := hmac.New(sha256.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	code := uint64(binary.BigEndian.Uint32(sum[off:]) & 0x7fffffff)
	mod := uint64(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, code%mod)
}

// Client talks to the consoles as the coordinator.
type Client struct {
	// UPSMAC and CoordinatorMAC are normalized (NormalizeMAC).
	UPSMAC         string
	CoordinatorMAC string
}

func (c *Client) do(ctx context.Context, con *Console, method, path string, body any, verify bool) error {
	u, err := url.JoinPath(con.URL, path)
	if err != nil {
		return err
	}
	var payload io.Reader
	if body != nil {
		// The console refuses a bare null
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if path != pathPair {
		req.Header.Set(challengeHeader, totp([]byte(con.Token+":"+c.UPSMAC), time.Now(), challengeDigits))
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: !verify},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, con.Address)
		},
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 == 2 {
		return nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode == http.StatusForbidden && path != pathPair {
		return ErrNotPaired
	}
	return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
}

// Pair hands the console our token. It replaces any UPS it was paired with.
// The owner's password goes along, so this insists on a valid certificate.
func (c *Client) Pair(ctx context.Context, con *Console, username, password string) error {
	return c.do(ctx, con, http.MethodPost, pathPair, map[string]string{
		"username":              username,
		"password":              password,
		"token":                 con.Token,
		"upsMac":                c.UPSMAC,
		"coordinatorConsoleMac": c.CoordinatorMAC,
	}, true)
}

// The calls below don't check the certificate, as UniFi doesn't either: an
// expired one must not get in the way of a shutdown, and they only carry a
// code that's good for about a minute, never the token.

// Unpair makes the console forget our token.
func (c *Client) Unpair(ctx context.Context, con *Console) error {
	return c.do(ctx, con, http.MethodPost, pathUnpair, struct{}{}, false)
}

// Ping checks that the console still knows our token.
func (c *Client) Ping(ctx context.Context, con *Console) error {
	return c.do(ctx, con, http.MethodGet, pathPing, nil, false)
}

// Shutdown powers the console off, or only makes it log the request (dryRun).
func (c *Client) Shutdown(ctx context.Context, con *Console, dryRun bool) error {
	return c.do(ctx, con, http.MethodPost, pathShutdown, map[string]bool{"dryRun": dryRun}, false)
}
