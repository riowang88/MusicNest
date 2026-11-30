package web

import (
	"net/http"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestAdminPasswordChange(t *testing.T) {
	h := newHarness(t)
	admin := h.login(testAdminPassword)
	other := h.login(testAdminPassword)
	listener := h.login(testListenerPassword)
	csrf := map[string]string{csrfHeader: admin.csrf}
	const newPW = "新的密码-abc123"

	// Listener sessions cannot change the admin password.
	expectStatus(t, h.do("POST", "/api/admin/password", map[string]string{"current": testAdminPassword, "new": newPW},
		map[string]string{csrfHeader: listener.csrf}, listener), http.StatusForbidden, "forbidden")
	// CSRF is required.
	expectStatus(t, h.do("POST", "/api/admin/password", map[string]string{"current": testAdminPassword, "new": newPW}, nil, admin),
		http.StatusForbidden, "csrf_failed")
	// Wrong current password.
	expectStatus(t, h.do("POST", "/api/admin/password", map[string]string{"current": "wrong", "new": newPW}, csrf, admin),
		http.StatusUnauthorized, "invalid_credentials")
	// Weak / overlong new password.
	expectStatus(t, h.do("POST", "/api/admin/password", map[string]string{"current": testAdminPassword, "new": "short"}, csrf, admin),
		http.StatusBadRequest, "weak_password")
	long := ""
	for i := 0; i < 25; i++ {
		long += "密" // 75 bytes
	}
	expectStatus(t, h.do("POST", "/api/admin/password", map[string]string{"current": testAdminPassword, "new": long}, csrf, admin),
		http.StatusBadRequest, "weak_password")

	// Env-locked hash is refused instead of silently not taking effect.
	h.envLock["AdminPasswordHash"] = true
	expectStatus(t, h.do("POST", "/api/admin/password", map[string]string{"current": testAdminPassword, "new": newPW}, csrf, admin),
		http.StatusConflict, "setting_env_locked")
	h.envLock["AdminPasswordHash"] = false

	expectStatus(t, h.do("POST", "/api/admin/password", map[string]string{"current": testAdminPassword, "new": newPW}, csrf, admin),
		http.StatusOK, "")
	if err := bcrypt.CompareHashAndPassword([]byte(h.cfg.GetString("AdminPasswordHash")), []byte(newPW)); err != nil {
		t.Fatalf("stored hash does not match new password: %v", err)
	}

	// The current session survives, other admin sessions are revoked,
	// listener sessions are untouched.
	expectStatus(t, h.do("GET", "/api/admin/settings", nil, nil, admin), http.StatusOK, "")
	expectStatus(t, h.do("GET", "/api/auth/me", nil, nil, other), http.StatusUnauthorized, "unauthorized")
	expectStatus(t, h.do("GET", "/api/auth/me", nil, nil, listener), http.StatusOK, "")

	// Old password no longer logs in; new one does.
	expectStatus(t, h.do("POST", "/api/auth/login", map[string]string{"password": testAdminPassword}, nil, nil), http.StatusUnauthorized, "invalid_credentials")
	h.login(newPW)
}
