package upsguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Outlet is the PDU outlet a console is plugged into.
type Outlet struct {
	// MAC is the PDU's.
	MAC   string `json:"mac"`
	Index int    `json:"index"`
	// OffWatts is the most the console draws while it's powered off.
	OffWatts float64 `json:"off_watts"`
}

// OutletState is what the PDU reports about an outlet.
type OutletState struct {
	Name  string
	On    bool
	Watts float64
}

// Controller switches PDU outlets through UniFi Network. It needs a local
// user that is an admin of the site: UniFi has no narrower role for this.
type Controller struct {
	// URL is the console's base URL, whose host name its certificate is valid for.
	URL string `json:"url"`
	// Address is the host:port to connect to, so that DNS isn't needed.
	Address string `json:"address"`
	Site    string `json:"site"`

	Username string `json:"-"`
	Password string `json:"-"`

	mu     sync.Mutex
	client *http.Client
	csrf   string
}

type apiResponse struct {
	Meta struct {
		RC  string `json:"rc"`
		Msg string `json:"msg"`
	} `json:"meta"`
	Data []json.RawMessage `json:"data"`
}

func (c *Controller) send(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		payload = bytes.NewReader(b)
	}
	u, err := url.JoinPath(c.URL, path)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, payload)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	// UniFi OS rotates it, and writes need the latest
	for _, h := range []string{"X-CSRF-Token", "X-Updated-CSRF-Token"} {
		if v := resp.Header.Get(h); v != "" {
			c.csrf = v
		}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, b, err
}

func (c *Controller) login(ctx context.Context) error {
	if c.Username == "" || c.Password == "" {
		return errors.New("no UniFi login configured")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	c.csrf = ""
	// This sends a password, so the certificate has to be valid
	c.client = &http.Client{
		Jar:     jar,
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, c.Address)
			},
		},
	}
	status, _, err := c.send(ctx, http.MethodPost, "/api/auth/login", map[string]any{
		"username": c.Username, "password": c.Password, "rememberMe": false,
	})
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("HTTP %d", status)
	}
	if err != nil {
		c.client = nil
		return fmt.Errorf("UniFi login: %w", err)
	}
	return nil
}

// api calls the site's API and returns the first entry of the answer, if any.
func (c *Controller) api(ctx context.Context, method, endpoint string, body any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := "/proxy/network/api/s/" + url.PathEscape(c.Site) + "/" + endpoint
	for fresh := false; ; {
		if c.client == nil {
			if err := c.login(ctx); err != nil {
				return nil, err
			}
			fresh = true
		}
		status, b, err := c.send(ctx, method, path, body)
		if err != nil {
			return nil, err
		}
		if status == http.StatusUnauthorized {
			c.client = nil
			if !fresh {
				continue
			}
		}
		var res apiResponse
		jsonErr := json.Unmarshal(b, &res)
		switch {
		case status != http.StatusOK || (jsonErr == nil && res.Meta.RC != "ok"):
			return nil, fmt.Errorf("%s %s: HTTP %d %s", method, endpoint, status, res.Meta.Msg)
		case jsonErr != nil:
			return nil, fmt.Errorf("%s %s: %w", method, endpoint, jsonErr)
		case len(res.Data) == 0:
			return nil, nil
		}
		return res.Data[0], nil
	}
}

// number takes numbers and numeric strings, as UniFi sends both.
func number(raw json.RawMessage) (float64, bool) {
	v, err := strconv.ParseFloat(strings.Trim(string(raw), `"`), 64)
	return v, err == nil
}

// Outlet reads the outlet, and fails if it couldn't be switched.
func (c *Controller) Outlet(ctx context.Context, o *Outlet) (OutletState, error) {
	raw, err := c.api(ctx, http.MethodGet, "self", nil)
	if err != nil {
		return OutletState{}, err
	}
	var self struct {
		Role string `json:"site_role"`
	}
	if raw != nil {
		if err := json.Unmarshal(raw, &self); err != nil {
			return OutletState{}, err
		}
	}
	if self.Role != "admin" {
		return OutletState{}, fmt.Errorf("the UniFi user %s has the role %q, switching outlets takes admin", c.Username, self.Role)
	}

	raw, err = c.api(ctx, http.MethodGet, "stat/device/"+strings.ToLower(o.MAC), nil)
	if err != nil {
		return OutletState{}, err
	}
	if raw == nil {
		return OutletState{}, fmt.Errorf("UniFi doesn't know the PDU %s", o.MAC)
	}
	var dev struct {
		State   int `json:"state"`
		Outlets []struct {
			Index int             `json:"index"`
			Name  string          `json:"name"`
			Relay bool            `json:"relay_state"`
			Power json.RawMessage `json:"outlet_power"`
		} `json:"outlet_table"`
	}
	if err := json.Unmarshal(raw, &dev); err != nil {
		return OutletState{}, err
	}
	if dev.State != 1 {
		return OutletState{}, fmt.Errorf("the PDU %s isn't connected (state %d)", o.MAC, dev.State)
	}
	for _, out := range dev.Outlets {
		if out.Index != o.Index {
			continue
		}
		watts, ok := number(out.Power)
		if !ok {
			return OutletState{}, fmt.Errorf("outlet %d doesn't report its power", o.Index)
		}
		return OutletState{Name: out.Name, On: out.Relay, Watts: watts}, nil
	}
	return OutletState{}, fmt.Errorf("the PDU %s has no outlet %d", o.MAC, o.Index)
}

// Cycle turns the outlet off and on again.
func (c *Controller) Cycle(ctx context.Context, o *Outlet) error {
	// Without an outlet UniFi would cycle all of them
	if o.Index < 1 {
		return fmt.Errorf("invalid outlet %d", o.Index)
	}
	_, err := c.api(ctx, http.MethodPost, "cmd/devmgr", map[string]any{
		"cmd":          "outlet-ctl",
		"mac":          strings.ToLower(o.MAC),
		"outlet_table": []map[string]int{{"index": o.Index}},
	})
	return err
}
