package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientIPTrustedProxies(t *testing.T) {
	h := newHarness(t)
	req := func(remote string, hdr map[string]string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		return r
	}
	cf := map[string]string{"CF-Connecting-IP": "203.0.113.7", "X-Forwarded-For": "198.51.100.1"}

	// Default: forwarding headers are ignored.
	if got := h.srv.clientIP(req("172.18.0.5:5000", cf)); got != "172.18.0.5" {
		t.Fatalf("untrusted peer: got %s", got)
	}
	h.cfg.values["WebTrustedProxies"] = "127.0.0.1, 172.16.0.0/12"
	if got := h.srv.clientIP(req("172.18.0.5:5000", cf)); got != "203.0.113.7" {
		t.Fatalf("trusted peer with CF header: got %s", got)
	}
	// A peer outside the list still cannot spoof.
	if got := h.srv.clientIP(req("192.0.2.9:5000", cf)); got != "192.0.2.9" {
		t.Fatalf("spoofed header from untrusted peer: got %s", got)
	}
	// X-Forwarded-For: right-most untrusted hop wins.
	xff := map[string]string{"X-Forwarded-For": "1.1.1.1, 198.51.100.4, 172.18.0.9"}
	if got := h.srv.clientIP(req("127.0.0.1:5000", xff)); got != "198.51.100.4" {
		t.Fatalf("xff: got %s", got)
	}
	// Garbage header falls back to the peer.
	if got := h.srv.clientIP(req("127.0.0.1:5000", map[string]string{"CF-Connecting-IP": "nope"})); got != "127.0.0.1" {
		t.Fatalf("garbage header: got %s", got)
	}
}

func TestLoginRateLimitPerForwardedClient(t *testing.T) {
	h := newHarness(t)
	h.cfg.values["WebTrustedProxies"] = "127.0.0.1"
	a := map[string]string{"CF-Connecting-IP": "203.0.113.1"}
	b := map[string]string{"CF-Connecting-IP": "203.0.113.2"}
	for i := 0; i < 5; i++ {
		expectStatus(t, h.do("POST", "/api/auth/login", map[string]string{"password": "wrong"}, a, nil), http.StatusUnauthorized, "invalid_credentials")
	}
	expectStatus(t, h.do("POST", "/api/auth/login", map[string]string{"password": "wrong"}, a, nil), http.StatusTooManyRequests, "rate_limited")
	// Another client behind the same tunnel is not locked out.
	expectStatus(t, h.do("POST", "/api/auth/login", map[string]string{"password": testAdminPassword}, b, nil), http.StatusOK, "")
}
