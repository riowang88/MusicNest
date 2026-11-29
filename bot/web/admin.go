package web

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

const (
	accountCallTimeout = 10 * time.Second
	defaultAuditLimit  = 50
	maxAuditLimit      = 200
	maxCookieBytes     = 64 << 10
)

// credentialKeyPattern matches plugin config keys that hold secrets.
var credentialKeyPattern = regexp.MustCompile(`(?i)(cookie|token|music_u|sp_dc|key|secret|password)`)

type maskedSecret struct {
	Key        string `json:"key,omitempty"`
	Configured bool   `json:"configured"`
	Masked     string `json:"masked,omitempty"`
	Length     int    `json:"length,omitempty"`
}

// maskSecret never returns more than the last 4 characters, and only for
// values long enough that those 4 do not meaningfully narrow the secret.
func maskSecret(key, value string) maskedSecret {
	v := strings.Trim(strings.TrimSpace(value), "`\"")
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(strings.ToUpper(v), "YOUR_") {
		return maskedSecret{Key: key, Configured: false}
	}
	m := maskedSecret{Key: key, Configured: true, Masked: "••••", Length: len(v)}
	if len(v) >= 16 {
		m.Masked = "••••" + v[len(v)-4:]
	}
	return m
}

type accountStatusDTO struct {
	LoggedIn      bool       `json:"logged_in"`
	UserID        string     `json:"user_id,omitempty"`
	Nickname      string     `json:"nickname,omitempty"`
	Summary       string     `json:"summary,omitempty"`
	AuthMode      string     `json:"auth_mode,omitempty"`
	SessionSource string     `json:"session_source,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at"`
}

type accountDTO struct {
	Platform        string            `json:"platform"`
	DisplayName     string            `json:"display_name"`
	Status          *accountStatusDTO `json:"status"`
	StatusError     *string           `json:"status_error"`
	Credentials     []maskedSecret    `json:"credentials"`
	CanImportCookie bool              `json:"can_import_cookie"`
	CanCheckCookie  bool              `json:"can_check_cookie"`
	SupportedLogins []string          `json:"supported_logins"`
	SupportsQR      bool              `json:"supports_qr"`
	CookieGuide     *cookieGuide      `json:"cookie_guide"`
	View            accountView       `json:"view"`
	// CheckedAt is when the status was probed; Refreshing means a background
	// probe is running and the page should fetch this card again.
	CheckedAt   *time.Time `json:"checked_at"`
	CheckMillis int64      `json:"check_ms,omitempty"`
	Refreshing  bool       `json:"refreshing"`
}

// credentialPairPattern matches "name=value" / "name: value" pairs whose name
// looks like a credential, so cookie strings are scrubbed even when the exact
// value was never seen by the server.
var credentialPairPattern = regexp.MustCompile(`(?i)\b([a-z0-9_]*(?:cookie|token|music_u|sessdata|sp_dc|bili_jct|uin|qm_keyst|psrf_[a-z_]*|secret|password|key)[a-z0-9_]*)(\s*[=:]\s*)([^;\s,"']+)`)

// rememberSecrets records values that must never be echoed for a platform.
// Values persist for the process lifetime so a cookie replaced in config is
// still scrubbed if a platform keeps echoing the old one.
func (s *Server) rememberSecrets(name string, values ...string) {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	if s.seenSecrets == nil {
		s.seenSecrets = map[string]map[string]struct{}{}
	}
	set := s.seenSecrets[name]
	if set == nil {
		set = map[string]struct{}{}
		s.seenSecrets[name] = set
	}
	for _, v := range values {
		v = strings.TrimSpace(strings.Trim(strings.TrimSpace(v), "`\""))
		if len(v) < 6 {
			continue
		}
		set[v] = struct{}{}
		// Also remember each cookie pair value on its own.
		for _, part := range strings.Split(v, ";") {
			if eq := strings.IndexByte(part, '='); eq >= 0 {
				if pv := strings.TrimSpace(part[eq+1:]); len(pv) >= 6 {
					set[pv] = struct{}{}
				}
			}
		}
	}
}

// redact scrubs every known secret for platform name from text.
func (s *Server) redact(name, text string, extra ...string) string {
	if text == "" {
		return text
	}
	values := append([]string{}, extra...)
	if s.opts.Config != nil {
		if cfg, ok := s.opts.Config.GetPluginConfig(name); ok {
			for k, v := range cfg {
				if credentialKeyPattern.MatchString(k) {
					values = append(values, fmt.Sprint(v))
				}
			}
		}
	}
	s.rememberSecrets(name, values...)

	s.secretsMu.Lock()
	secrets := make([]string, 0, len(s.seenSecrets[name]))
	for v := range s.seenSecrets[name] {
		secrets = append(secrets, v)
	}
	s.secretsMu.Unlock()
	// Longest first so a full cookie is replaced before its pieces.
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, secret := range secrets {
		text = strings.ReplaceAll(text, secret, "[redacted]")
	}
	// Redact first (on the full text), then strip HTML and truncate: some
	// platforms return their whole upstream error page as the message.
	return sanitizeUpstreamText(credentialPairPattern.ReplaceAllString(text, "$1$2[redacted]"))
}

// redactLines redacts a multi-line plugin summary line by line, so the line
// structure survives (redact collapses whitespace) and the card view can
// still split it into key/value pairs.
func (s *Server) redactLines(name, text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if r := s.redact(name, line); strings.TrimSpace(r) != "" {
			out = append(out, r)
		}
	}
	return strings.Join(out, "\n")
}

// buildAccount returns the account with a freshly probed status (after an
// import, QR login or check).
func (s *Server) buildAccount(ctx context.Context, name string) accountDTO {
	return s.buildAccountMode(ctx, name, statusForce)
}

func (s *Server) buildAccountMode(ctx context.Context, name string, mode statusMode) accountDTO {
	plat := s.opts.Platforms.Get(name)
	meta, _ := s.opts.Platforms.Meta(name)
	out := accountDTO{
		Platform:        name,
		DisplayName:     meta.DisplayName,
		Credentials:     []maskedSecret{},
		SupportedLogins: []string{},
		View:            accountView{State: "unsupported", Label: "不支持查询", Details: []detailPair{}},
	}
	if out.DisplayName == "" {
		out.DisplayName = name
	}
	if s.opts.Config != nil {
		if cfg, ok := s.opts.Config.GetPluginConfig(name); ok {
			keys := make([]string, 0, len(cfg))
			for k := range cfg {
				if credentialKeyPattern.MatchString(k) {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			for _, k := range keys {
				out.Credentials = append(out.Credentials, maskSecret(k, fmt.Sprint(cfg[k])))
			}
		}
	}
	if plat == nil {
		return out
	}
	_, out.CanImportCookie = plat.(platform.CookieImporter)
	_, out.CanCheckCookie = plat.(platform.CookieChecker)
	_, out.SupportsQR = supportsQR(plat)
	if spec, ok := cookieSpecs[name]; ok && out.CanImportCookie {
		g := spec.Guide
		out.CookieGuide = &g
	}
	if lp, ok := plat.(platform.LoginMethodProvider); ok {
		out.SupportedLogins = append(out.SupportedLogins, lp.SupportedLoginMethods()...)
	}
	if sp, ok := plat.(platform.AccountStatusProvider); ok {
		res, refreshing := s.accountStatus(ctx, name, sp, mode)
		out.Refreshing = refreshing
		if res == nil {
			out.View = accountView{State: "loading", Label: "查询中", Details: []detailPair{}}
			return out
		}
		out.Status, out.StatusError = res.Status, res.StatusErr
		checked := res.CheckedAt.UTC()
		out.CheckedAt = &checked
		out.CheckMillis = res.Duration.Milliseconds()
		if len(out.SupportedLogins) == 0 && len(res.Supported) > 0 {
			out.SupportedLogins = append(out.SupportedLogins, res.Supported...)
		}
		out.View = s.buildAccountView(ctx, plat, &out)
		if res.TimedOut {
			out.View.State, out.View.Label = "timeout", "检查超时"
			out.View.Health = fmt.Sprintf("状态查询超过 %d 秒，稍后自动重试；下面是上次的结果", int(s.statusCache.timeout.Seconds()))
			if res.Status == nil && res.StatusErr == nil {
				out.View.Health = fmt.Sprintf("状态查询超过 %d 秒，稍后自动重试", int(s.statusCache.timeout.Seconds()))
			}
		}
		return out
	}
	out.View = s.buildAccountView(ctx, plat, &out)
	return out
}

func accountGroup(a accountDTO) int {
	switch {
	case a.SupportsQR:
		return 0
	case a.CanImportCookie:
		return 1
	case a.CanCheckCookie || a.Status != nil || a.StatusError != nil:
		return 2 // status / check only (spotify, youtubemusic)
	default:
		return 3 // no account at all
	}
}

type cookieRequest struct {
	Cookie string `json:"cookie"`
}

func (s *Server) handleAccountCookie(w http.ResponseWriter, r *http.Request) {
	name, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	importer, ok := s.opts.Platforms.Get(name).(platform.CookieImporter)
	if !ok {
		writeError(w, http.StatusConflict, "not_supported", name+" does not support cookie import")
		return
	}
	var req cookieRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "body must be {\"cookie\": \"...\"}")
		return
	}
	raw := strings.TrimSpace(req.Cookie)
	if raw == "" || len(raw) > maxCookieBytes {
		writeError(w, http.StatusBadRequest, "bad_request", "cookie must be non-empty and under 64 KiB")
		return
	}
	scrub := cookieValues(raw)
	an := analyzeCookieInput(name, raw)
	if !an.OK {
		msg := "没有识别出需要的 Cookie"
		if len(an.Missing) > 0 {
			msg = "缺少 " + strings.Join(an.Missing, "、")
		}
		if len(an.Warnings) > 0 {
			msg += "。" + strings.Join(an.Warnings, " ")
		}
		s.audit(r, roleAdmin, "account.cookie_import", name, map[string]any{"format": an.Format, "missing": an.Missing}, false)
		writeErrorWith(w, http.StatusBadRequest, "bad_request", msg, map[string]any{"analysis": an})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := importer.ImportCookie(ctx, an.normalized)
	if err != nil {
		s.audit(r, roleAdmin, "account.cookie_import", name, map[string]any{"error": s.redact(name, err.Error(), scrub...), "format": an.Format}, false)
		status, code := platformErrorStatus(err)
		if code == "upstream_error" {
			status, code = http.StatusBadRequest, "bad_request"
		}
		writeError(w, status, code, s.redact(name, err.Error(), scrub...))
		return
	}
	s.audit(r, roleAdmin, "account.cookie_import", name, map[string]any{"updated": res.Updated, "format": an.Format, "recognized": an.Recognized}, true)
	writeJSON(w, http.StatusOK, map[string]any{
		"updated":  res.Updated,
		"message":  s.redact(name, res.Message, scrub...),
		"analysis": an,
		"account":  s.buildAccount(r.Context(), name),
	})
}

// handleAccountCookieParse previews what a pasted cookie blob contains for
// the platform: recognised / missing cookie names only, never values.
func (s *Server) handleAccountCookieParse(w http.ResponseWriter, r *http.Request) {
	name, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	if _, ok := s.opts.Platforms.Get(name).(platform.CookieImporter); !ok {
		writeError(w, http.StatusConflict, "not_supported", name+" does not support cookie import")
		return
	}
	var req cookieRequest
	if err := decodeJSON(r, &req); err != nil || len(req.Cookie) > maxCookieBytes {
		writeError(w, http.StatusBadRequest, "bad_request", "body must be {\"cookie\": \"...\"} under 64 KiB")
		return
	}
	writeJSON(w, http.StatusOK, analyzeCookieInput(name, req.Cookie))
}

func (s *Server) handleAccountCheck(w http.ResponseWriter, r *http.Request) {
	name, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	checker, ok := s.opts.Platforms.Get(name).(platform.CookieChecker)
	if !ok {
		writeError(w, http.StatusConflict, "not_supported", name+" does not support cookie checks")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), accountCallTimeout)
	defer cancel()
	res, err := checker.CheckCookie(ctx)
	if err != nil {
		msg := s.redact(name, err.Error())
		s.audit(r, roleAdmin, "account.cookie_check", name, map[string]any{"error": msg}, false)
		writeError(w, http.StatusBadGateway, "upstream_error", msg)
		return
	}
	s.statusCache.invalidate(name)
	s.audit(r, roleAdmin, "account.cookie_check", name, map[string]any{"ok": res.OK}, true)
	writeJSON(w, http.StatusOK, map[string]any{"ok": res.OK, "message": s.redact(name, res.Message)})
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	limit := defaultAuditLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be a positive integer")
			return
		}
		limit = min(n, maxAuditLimit)
	}
	var before uint64
	if raw := r.URL.Query().Get("before"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "before must be an entry id")
			return
		}
		before = n
	}
	entries, err := s.opts.Store.ListWebAudit(r.Context(), limit, uint(before))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "list audit log")
		return
	}
	type entryDTO struct {
		ID        uint      `json:"id"`
		CreatedAt time.Time `json:"created_at"`
		Actor     string    `json:"actor"`
		Action    string    `json:"action"`
		Target    string    `json:"target"`
		Detail    string    `json:"detail"`
		IP        string    `json:"ip"`
		Success   bool      `json:"success"`
	}
	out := make([]entryDTO, 0, len(entries))
	for _, e := range entries {
		out = append(out, entryDTO{e.ID, e.CreatedAt.UTC(), e.Actor, e.Action, e.Target, e.Detail, e.IP, e.Success})
	}
	var next any
	if len(entries) == limit && len(entries) > 0 {
		next = entries[len(entries)-1].ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": out, "next_before": next})
}
