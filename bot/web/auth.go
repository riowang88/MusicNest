package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"golang.org/x/crypto/bcrypt"
)

const (
	sessionCookieName = "mn_session"
	csrfHeader        = "X-CSRF-Token"
	apiKeyHeader      = "X-API-Key"

	roleAdmin    = "admin"
	roleListener = "listener"

	viaSession   = "session"
	viaAPIKey    = "api_key"
	viaAnonymous = "anonymous"

	// WebAuthMode values (see config.WebAuthAll / config.WebAuthAdmin).
	authModeAll   = "all"
	authModeAdmin = "admin"

	// anonymousCSRFToken is what an anonymous (WebAuthMode=admin) browser
	// sends in X-CSRF-Token. It is not secret: a custom header cannot be set
	// cross-origin without a CORS preflight, which this server never grants,
	// and the Origin check still applies.
	anonymousCSRFToken = "anonymous"

	adminSessionTTL    = 12 * time.Hour
	listenerSessionTTL = 30 * 24 * time.Hour
	touchInterval      = time.Minute
)

type level int

const (
	levelListener level = iota
	levelAdmin
)

// routeOption tweaks how require authenticates a route.
type routeOption int

const (
	// allowQueryKey accepts ?key=<ListenerAPIKey> on GET, for <audio src> and
	// smart speakers that cannot set headers.
	allowQueryKey routeOption = iota + 1
)

type principal struct {
	Role    string
	Via     string
	Session *db.WebSessionModel
}

type principalKey struct{}

func principalFrom(ctx context.Context) *principal {
	p, _ := ctx.Value(principalKey{}).(*principal)
	return p
}

// Admin password constraints. bcrypt silently ignores bytes past 72, so a
// longer password is rejected instead of being truncated.
const (
	minPasswordRunes = 8
	maxPasswordBytes = 72
)

var (
	ErrPasswordEmpty    = errors.New("密码为空")
	ErrPasswordTooShort = fmt.Errorf("密码至少 %d 个字符", minPasswordRunes)
	ErrPasswordTooLong  = fmt.Errorf("密码不能超过 %d 字节（约 %d 个汉字）", maxPasswordBytes, maxPasswordBytes/3)
)

// ValidateNewPassword checks a new admin password against the constraints above.
func ValidateNewPassword(password string) error {
	switch {
	case password == "":
		return ErrPasswordEmpty
	case utf8.RuneCountInString(password) < minPasswordRunes:
		return ErrPasswordTooShort
	case len(password) > maxPasswordBytes:
		return ErrPasswordTooLong
	}
	return nil
}

// HashPassword returns a bcrypt hash suitable for AdminPasswordHash.
func HashPassword(password string) (string, error) {
	if err := ValidateNewPassword(password); err != nil {
		return "", err
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

func isUnsafeMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// clientIP returns the address used for login rate limiting and the audit
// log. Forwarding headers are honoured only when the direct peer is listed in
// WebTrustedProxies (IPs or CIDRs, comma separated), e.g. a cloudflared
// container; otherwise any client could spoof its own address.
func (s *Server) clientIP(r *http.Request) string {
	peer := remoteHost(r)
	if !ipInList(peer, s.cfgString("WebTrustedProxies")) {
		return peer
	}
	if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); net.ParseIP(v) != nil {
		return v
	}
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		// The right-most entry not added by a trusted proxy is the client.
		parts := strings.Split(fwd, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			ip := strings.TrimSpace(parts[i])
			if net.ParseIP(ip) == nil {
				break
			}
			if i == 0 || !ipInList(ip, s.cfgString("WebTrustedProxies")) {
				return ip
			}
		}
	}
	if v := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(v) != nil {
		return v
	}
	return peer
}

// ipInList reports whether ip matches one of the comma/space separated IPs or
// CIDRs in list.
func ipInList(ip, list string) bool {
	addr := net.ParseIP(ip)
	if addr == nil || strings.TrimSpace(list) == "" {
		return false
	}
	for _, item := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		if strings.Contains(item, "/") {
			if _, n, err := net.ParseCIDR(item); err == nil && n.Contains(addr) {
				return true
			}
			continue
		}
		if p := net.ParseIP(item); p != nil && p.Equal(addr) {
			return true
		}
	}
	return false
}

// requestAPIKey extracts an API key from headers (or the query when allowed).
func requestAPIKey(r *http.Request, allowQuery bool) string {
	if k := strings.TrimSpace(r.Header.Get(apiKeyHeader)); k != "" {
		return k
	}
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if allowQuery && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return strings.TrimSpace(r.URL.Query().Get("key"))
	}
	return ""
}

// authenticate identifies the caller. It returns (nil, nil) when no
// credentials were presented and an error for presented-but-invalid ones.
func (s *Server) authenticate(r *http.Request, allowQuery bool) (*principal, error) {
	if key := requestAPIKey(r, allowQuery); key != "" {
		configured := s.cfgString("ListenerAPIKey")
		if configured == "" || !constantTimeEqual(key, configured) {
			return nil, errors.New("invalid api key")
		}
		return &principal{Role: roleListener, Via: viaAPIKey}, nil
	}

	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return s.anonymousPrincipal(), nil
	}
	if s.opts.Store == nil {
		return nil, errors.New("session store not configured")
	}
	now := s.opts.Now()
	sess, err := s.opts.Store.FindWebSession(r.Context(), hashToken(cookie.Value), now)
	if err != nil {
		// An expired cookie must not lock a visitor out of pages that
		// need no login at all.
		if p := s.anonymousPrincipal(); p != nil {
			return p, nil
		}
		return nil, errors.New("session expired or invalid")
	}
	if now.Sub(sess.LastSeenAt) > touchInterval {
		_ = s.opts.Store.TouchWebSession(r.Context(), sess.ID, now)
	}
	return &principal{Role: sess.Role, Via: viaSession, Session: sess}, nil
}

// authMode returns the effective WebAuthMode ("all" unless set to "admin").
func (s *Server) authMode() string {
	if strings.EqualFold(s.cfgString("WebAuthMode"), authModeAdmin) {
		return authModeAdmin
	}
	return authModeAll
}

// anonymousPrincipal is the listener identity given to callers without
// credentials when WebAuthMode=admin, and nil otherwise.
func (s *Server) anonymousPrincipal() *principal {
	if s.authMode() != authModeAdmin {
		return nil
	}
	return &principal{Role: roleListener, Via: viaAnonymous}
}

// require wraps h with authentication, authorization and CSRF checks.
func (s *Server) require(min level, h http.HandlerFunc, opts ...routeOption) http.HandlerFunc {
	allowQuery := false
	for _, o := range opts {
		if o == allowQueryKey {
			allowQuery = true
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.authenticate(r, allowQuery)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", err.Error())
			return
		}
		if p == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		if min == levelAdmin {
			if p.Via == viaAPIKey {
				writeError(w, http.StatusForbidden, "forbidden", "api keys only grant listener access")
				return
			}
			if p.Via == viaAnonymous {
				writeError(w, http.StatusUnauthorized, "unauthorized", "admin login required")
				return
			}
			if p.Role != roleAdmin {
				writeError(w, http.StatusForbidden, "forbidden", "admin session required")
				return
			}
		}
		if p.Via == viaAnonymous && isUnsafeMethod(r.Method) {
			if !sameOrigin(r) || r.Header.Get(csrfHeader) != anonymousCSRFToken {
				writeError(w, http.StatusForbidden, "csrf_failed", "cross-origin request rejected")
				return
			}
		}
		if p.Via == viaSession && isUnsafeMethod(r.Method) {
			if !sameOrigin(r) {
				writeError(w, http.StatusForbidden, "csrf_failed", "cross-origin request rejected")
				return
			}
			token := r.Header.Get(csrfHeader)
			if token == "" || !constantTimeEqual(token, p.Session.CSRFToken) {
				writeError(w, http.StatusForbidden, "csrf_failed", "missing or invalid "+csrfHeader)
				return
			}
		}
		h(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	}
}

// sameOrigin accepts requests without an Origin header (non-browser clients,
// and the CSRF token still applies) and those whose Origin host matches Host.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	if fwd := r.Header.Get("X-Forwarded-Host"); fwd != "" && strings.EqualFold(u.Host, strings.TrimSpace(strings.Split(fwd, ",")[0])) {
		return true
	}
	return false
}

func requestIsHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

type loginRequest struct {
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if wait := s.limiter.blockedFor(ip); wait > 0 {
		secs := int(wait.Seconds() + 0.999)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeErrorWith(w, http.StatusTooManyRequests, "rate_limited", "too many failed logins; try again later",
			map[string]any{"retry_after_seconds": secs})
		return
	}
	var req loginRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "body must be {\"password\": \"...\"}")
		return
	}

	adminHash := s.cfgString("AdminPasswordHash")
	listenerPassword := s.cfgString("ListenerPassword")
	if adminHash == "" && listenerPassword == "" {
		writeError(w, http.StatusServiceUnavailable, "login_disabled", "no AdminPasswordHash or ListenerPassword configured")
		return
	}

	role := ""
	if adminHash != "" && req.Password != "" && bcrypt.CompareHashAndPassword([]byte(adminHash), []byte(req.Password)) == nil {
		role = roleAdmin
	} else if listenerPassword != "" && req.Password != "" && constantTimeEqual(req.Password, listenerPassword) {
		role = roleListener
	}
	if role == "" {
		s.limiter.fail(ip)
		s.audit(r, "anonymous", "auth.login_failed", "", nil, false)
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "wrong password")
		return
	}
	s.limiter.reset(ip)

	token, err := randomToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "generate session token")
		return
	}
	csrf, err := randomToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "generate csrf token")
		return
	}
	now := s.opts.Now()
	ttl := listenerSessionTTL
	if role == roleAdmin {
		ttl = adminSessionTTL
	}
	ua := r.UserAgent()
	if len(ua) > 256 {
		ua = ua[:256]
	}
	sess := &db.WebSessionModel{
		ID:         hashToken(token),
		Role:       role,
		CSRFToken:  csrf,
		CreatedAt:  now,
		ExpiresAt:  now.Add(ttl),
		LastSeenAt: now,
		IP:         ip,
		UserAgent:  ua,
	}
	if s.opts.Store == nil {
		writeError(w, http.StatusInternalServerError, "internal", "session store not configured")
		return
	}
	if err := s.opts.Store.CreateWebSession(r.Context(), sess); err != nil {
		s.logError("create web session failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal", "create session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  sess.ExpiresAt,
		MaxAge:   int(ttl.Seconds()),
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	if role == roleAdmin {
		s.audit(r, roleAdmin, "auth.login", "", nil, true)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"role":       role,
		"csrf_token": csrf,
		"expires_at": sess.ExpiresAt.UTC(),
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	if p.Via == viaAnonymous {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if p.Via != viaSession {
		writeError(w, http.StatusBadRequest, "bad_request", "logout applies to cookie sessions only")
		return
	}
	if err := s.opts.Store.DeleteWebSession(r.Context(), p.Session.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "delete session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	if p.Role == roleAdmin {
		s.audit(r, roleAdmin, "auth.logout", "", nil, true)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	out := map[string]any{"role": p.Role, "auth": p.Via, "auth_mode": s.authMode()}
	if p.Via == viaAnonymous {
		out["csrf_token"] = anonymousCSRFToken
		out["admin_login_available"] = s.cfgString("AdminPasswordHash") != ""
	}
	if p.Session != nil {
		out["csrf_token"] = p.Session.CSRFToken
		out["expires_at"] = p.Session.ExpiresAt.UTC()
	}
	writeJSON(w, http.StatusOK, out)
}

// audit records an admin-relevant action. detail must not contain secrets.
func (s *Server) audit(r *http.Request, actor, action, target string, detail any, success bool) {
	if s.opts.Store == nil {
		return
	}
	entry := &db.WebAuditLogModel{
		CreatedAt: s.opts.Now(),
		Actor:     actor,
		Action:    action,
		Target:    target,
		IP:        s.clientIP(r),
		Success:   success,
	}
	if detail != nil {
		if b, err := json.Marshal(detail); err == nil {
			entry.Detail = string(b)
		}
	}
	// Audit writes must not be lost to a client disconnect.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	if err := s.opts.Store.AppendWebAudit(ctx, entry); err != nil {
		s.logWarn("failed to write web audit entry", "action", action, "error", err)
	}
}

// loginLimiter counts failed logins per client IP in a fixed window.
type loginLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	now     func() time.Time
	entries map[string]*limiterEntry
}

type limiterEntry struct {
	count int
	start time.Time
}

func newLoginLimiter(max int, window time.Duration, now func() time.Time) *loginLimiter {
	return &loginLimiter{max: max, window: window, now: now, entries: make(map[string]*limiterEntry)}
}

// blockedFor returns how long ip must wait, or 0 if it may try.
func (l *loginLimiter) blockedFor(ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[ip]
	if !ok {
		return 0
	}
	elapsed := l.now().Sub(e.start)
	if elapsed >= l.window {
		delete(l.entries, ip)
		return 0
	}
	if e.count >= l.max {
		return l.window - elapsed
	}
	return 0
}

func (l *loginLimiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.entries) > 4096 {
		for k, e := range l.entries {
			if now.Sub(e.start) >= l.window {
				delete(l.entries, k)
			}
		}
	}
	e, ok := l.entries[ip]
	if !ok || now.Sub(e.start) >= l.window {
		l.entries[ip] = &limiterEntry{count: 1, start: now}
		return
	}
	e.count++
}

func (l *loginLimiter) reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, ip)
}
