package fileserver

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCORS(t *testing.T) {
	handler := CORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("body"))
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/media.m3u8", nil)
	req.Header.Set("Origin", "https://www.gstatic.com")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "body" || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("GET: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodOptions, "/media.m3u8", nil)
	req.Header.Set("Origin", "https://www.gstatic.com")
	req.Header.Set("Access-Control-Request-Method", "GET")
	req.Header.Set("Access-Control-Request-Headers", "range")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || rec.Header().Get("Access-Control-Allow-Headers") == "" {
		t.Fatalf("preflight: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
}

func TestOutboundIPAcceptsIPv6(t *testing.T) {
	for _, addr := range []string{"::1", "[::1]:7000"} {
		ip, err := outboundIP(addr)
		if err != nil {
			t.Fatalf("outboundIP(%q): %v", addr, err)
		}
		if parsed := net.ParseIP(ip); parsed == nil || !parsed.IsLoopback() {
			t.Fatalf("outboundIP(%q) = %q, want a loopback address", addr, ip)
		}
	}
}
