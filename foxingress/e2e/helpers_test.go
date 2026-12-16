// Package e2e exercises foxIngress end to end: a real config, the real
// listeners, and real clients talking to real backend servers.
//
// It lives in its own package so that the harness in internal/testenv may
// import the listener packages without creating an import cycle.
package e2e

import (
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"
)

const requestTimeout = 10 * time.Second

// httpClientVia returns a client that sends every request to addr, no matter
// what hostname the URL names. That is what lets a test drive virtual-host
// routing without touching DNS.
func httpClientVia(addr string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			},
			DisableKeepAlives: true,
		},
		Timeout: requestTimeout,
	}
}

// itoa is strconv.Itoa, named short because label construction is noisy.
func itoa(i int) string {
	return strconv.Itoa(i)
}

// addrParts splits a host:port into its pieces for use in a BackendRef.
func addrParts(t *testing.T, addr string) (string, int) {
	t.Helper()

	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split %q: %v", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse port %q: %v", portStr, err)
	}
	return host, port
}

// get performs a GET and returns the response body.
func get(t *testing.T, client *http.Client, url string) string {
	t.Helper()

	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body of %s: %v", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d, body %q", url, resp.StatusCode, body)
	}
	return string(body)
}

// mustFail asserts that a request does not succeed, which is how foxIngress
// signals "no backend for this hostname": it simply closes the connection.
func mustFail(t *testing.T, client *http.Client, url string) {
	t.Helper()

	resp, err := client.Get(url)
	if err != nil {
		return
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	body, _ := io.ReadAll(resp.Body)
	t.Fatalf("GET %s unexpectedly succeeded: status %d, body %q", url, resp.StatusCode, body)
}
