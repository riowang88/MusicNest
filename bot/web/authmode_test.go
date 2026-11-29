package web

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func (h *harness) setCfg(key, value string) {
	h.cfg.mu.Lock()
	defer h.cfg.mu.Unlock()
	h.cfg.values[key] = value
}

func TestAuthModeAllStillRequiresLogin(t *testing.T) {
	h := newHarness(t)
	h.setCfg("WebAuthMode", "all")
	expectStatus(t, h.do("GET", "/api/search?q=x", nil, nil, nil), http.StatusUnauthorized, "unauthorized")
	expectStatus(t, h.do("GET", "/api/auth/me", nil, nil, nil), http.StatusUnauthorized, "unauthorized")
}

func TestAuthModeAdminOpensListenerRoutesOnly(t *testing.T) {
	h := newHarness(t)
	h.setCfg("WebAuthMode", "admin")

	expectStatus(t, h.do("GET", "/api/search?q=x", nil, nil, nil), http.StatusOK, "")
	expectStatus(t, h.do("GET", "/api/platforms", nil, nil, nil), http.StatusOK, "")

	body := expectStatus(t, h.do("GET", "/api/auth/me", nil, nil, nil), http.StatusOK, "")
	var me struct {
		Role       string `json:"role"`
		Auth       string `json:"auth"`
		AuthMode   string `json:"auth_mode"`
		CSRF       string `json:"csrf_token"`
		AdminLogin bool   `json:"admin_login_available"`
	}
	if err := json.Unmarshal([]byte(body), &me); err != nil {
		t.Fatal(err)
	}
	if me.Role != roleListener || me.Auth != viaAnonymous || me.AuthMode != "admin" || me.CSRF != anonymousCSRFToken || !me.AdminLogin {
		t.Fatalf("unexpected me: %s", body)
	}

	// Admin routes still need the admin password: 401 so the UI shows login.
	for _, p := range []string{"/api/admin/accounts", "/api/admin/settings", "/api/admin/audit"} {
		expectStatus(t, h.do("GET", p, nil, nil, nil), http.StatusUnauthorized, "unauthorized")
	}
	// A listener session is still not an admin.
	listener := h.login(testListenerPassword)
	expectStatus(t, h.do("GET", "/api/admin/settings", nil, nil, listener), http.StatusForbidden, "forbidden")
	// An admin session works as before.
	admin := h.login(testAdminPassword)
	expectStatus(t, h.do("GET", "/api/admin/settings", nil, nil, admin), http.StatusOK, "")
	// A wrong API key is still rejected, not downgraded to anonymous.
	expectStatus(t, h.do("GET", "/api/search?q=x", nil, map[string]string{"X-API-Key": "wrong"}, nil), http.StatusUnauthorized, "unauthorized")
}

func TestAuthModeAdminAnonymousCSRF(t *testing.T) {
	h := newHarness(t)
	h.setCfg("WebAuthMode", "admin")
	dl := map[string]string{"platform": "fakedirect", "track_id": "1"}

	expectStatus(t, h.do("POST", "/api/downloads", dl, nil, nil), http.StatusForbidden, "csrf_failed")
	expectStatus(t, h.do("POST", "/api/downloads", dl, map[string]string{csrfHeader: "x"}, nil), http.StatusForbidden, "csrf_failed")
	expectStatus(t, h.do("POST", "/api/downloads", dl, map[string]string{csrfHeader: anonymousCSRFToken, "Origin": "https://evil.example"}, nil), http.StatusForbidden, "csrf_failed")

	// With the header and same origin the request reaches the handler (this
	// harness has no library, so it stops there instead of at CSRF).
	resp := h.do("POST", "/api/downloads", dl, map[string]string{csrfHeader: anonymousCSRFToken}, nil)
	body := readBody(t, resp)
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
		t.Fatalf("anonymous same-origin request rejected: %d %s", resp.StatusCode, body)
	}

	// Logout is a harmless no-op for anonymous visitors.
	expectStatus(t, h.do("POST", "/api/auth/logout", nil, map[string]string{csrfHeader: anonymousCSRFToken}, nil), http.StatusNoContent, "")
}

func TestAuthModeAdminExpiredCookieFallsBackToAnonymous(t *testing.T) {
	h := newHarness(t)
	listener := h.login(testListenerPassword)
	h.now = h.now.Add(listenerSessionTTL + time.Hour)

	expectStatus(t, h.do("GET", "/api/search?q=x", nil, nil, listener), http.StatusUnauthorized, "unauthorized")
	h.setCfg("WebAuthMode", "admin")
	expectStatus(t, h.do("GET", "/api/search?q=x", nil, nil, listener), http.StatusOK, "")
}

func TestAuthModeEditableSetting(t *testing.T) {
	h := newHarness(t)
	admin := h.login(testAdminPassword)
	hdr := map[string]string{csrfHeader: admin.csrf}
	expectStatus(t, h.do("PATCH", "/api/admin/settings", map[string]any{"values": map[string]any{"WebAuthMode": "open"}}, hdr, admin), http.StatusBadRequest, "")
	expectStatus(t, h.do("PATCH", "/api/admin/settings", map[string]any{"values": map[string]any{"WebAuthMode": "admin"}}, hdr, admin), http.StatusOK, "")
	if got := h.cfg.GetString("WebAuthMode"); got != "admin" {
		t.Fatalf("WebAuthMode = %q", got)
	}
	expectStatus(t, h.do("GET", "/api/search?q=x", nil, nil, nil), http.StatusOK, "")
}
