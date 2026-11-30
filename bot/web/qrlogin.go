package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/skip2/go-qrcode"
)

// QR login states reported by GET /api/admin/accounts/{platform}/qr/{id}.
const (
	qrStateWaiting   = "waiting"
	qrStateScanned   = "scanned"
	qrStateConfirmed = "confirmed"
	qrStateSuccess   = "success"
	qrStateExpired   = "expired"
	qrStateCanceled  = "canceled"
	qrStateFailed    = "failed"
)

const (
	qrDefaultLifetime = 3 * time.Minute
	qrMaxLifetime     = 5 * time.Minute
	qrStartTimeout    = 20 * time.Second
	qrCancelTimeout   = 5 * time.Second
)

// qrSession is one in-flight (or just finished) QR login. Its Poll goroutine
// is the only writer of state/message after start.
type qrSession struct {
	id        string
	platform  string
	cancelID  string
	provider  platform.QRLoginProvider
	plugin    *platform.QRLoginSession
	expiresAt time.Time
	ip        string
	cancel    context.CancelFunc
	done      chan struct{}

	mu      sync.Mutex
	state   string
	message string
}

func (q *qrSession) snapshot() (state, message string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.state, q.message
}

func qrFinal(state string) bool {
	switch state {
	case qrStateSuccess, qrStateExpired, qrStateCanceled, qrStateFailed:
		return true
	}
	return false
}

// set records a state change. Final states are sticky: once a session has
// ended, later updates (e.g. the plugin's own "cancelled" echo after we
// cancelled it) are ignored. It reports whether the state changed.
func (q *qrSession) set(state, message string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if qrFinal(q.state) {
		return false
	}
	q.state, q.message = state, message
	return true
}

// qrManager owns every QR login goroutine. At most one session per platform is
// kept: starting a new one cancels the previous, and the last finished one is
// retained (bounded by the number of platforms) so the browser can read its
// final state.
type qrManager struct {
	mu       sync.Mutex
	sessions map[string]*qrSession // platform -> latest session
	baseCtx  context.Context
	stop     context.CancelFunc
	wg       sync.WaitGroup
	// maxLifetime caps plugin-provided timeouts; tests shorten it.
	maxLifetime time.Duration
}

func newQRManager() *qrManager {
	ctx, cancel := context.WithCancel(context.Background())
	return &qrManager{sessions: map[string]*qrSession{}, baseCtx: ctx, stop: cancel, maxLifetime: qrMaxLifetime}
}

// close cancels every running session (server shutdown).
func (m *qrManager) close() {
	m.stop()
}

// active returns the number of running Poll goroutines (tests).
func (m *qrManager) running() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, q := range m.sessions {
		select {
		case <-q.done:
		default:
			n++
		}
	}
	return n
}

func (m *qrManager) get(name, id string) *qrSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.sessions[name]
	if q == nil || !constantTimeEqual(q.id, id) {
		return nil
	}
	return q
}

// replace installs q as the platform's session and returns the one it
// displaced (if any) so the caller can cancel it outside the lock.
func (m *qrManager) replace(name string, q *qrSession) *qrSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.sessions[name]
	m.sessions[name] = q
	return old
}

// cancelSession stops q: the plugin's own cancel hook, then our context. It
// waits briefly for the Poll goroutine so the platform is idle afterwards.
func (m *qrManager) cancelSession(q *qrSession, message string) {
	if q == nil {
		return
	}
	q.set(qrStateCanceled, message)
	if q.cancelID != "" {
		ctx, cancel := context.WithTimeout(context.Background(), qrCancelTimeout)
		_ = q.provider.CancelQRLogin(ctx, q.cancelID)
		cancel()
	}
	q.cancel()
	select {
	case <-q.done:
	case <-time.After(qrCancelTimeout):
	}
}

// qrStateFrom maps plugin state names (pending/scanned/success/expired/
// cancelled/failed) onto the web contract.
func qrStateFrom(update platform.QRLoginUpdate) string {
	switch strings.ToLower(strings.TrimSpace(update.State)) {
	case "pending", "waiting", "":
		if update.Final {
			return qrStateFailed
		}
		return qrStateWaiting
	case "scanned":
		return qrStateScanned
	case "confirmed":
		return qrStateConfirmed
	case "success":
		return qrStateSuccess
	case "expired":
		return qrStateExpired
	case "cancelled", "canceled":
		return qrStateCanceled
	case "failed":
		return qrStateFailed
	default:
		if update.Final {
			return qrStateFailed
		}
		return qrStateWaiting
	}
}

var qrDefaultMessages = map[string]string{
	qrStateWaiting:   "等待扫码",
	qrStateScanned:   "已扫码，请在手机上确认",
	qrStateConfirmed: "已确认，正在登录",
	qrStateSuccess:   "登录成功",
	qrStateExpired:   "二维码已过期",
	qrStateCanceled:  "已取消",
	qrStateFailed:    "登录失败",
}

// qrErrorMessage turns a plugin error into an admin-facing message. Netease's
// risk-control gate (-462) is common from datacenter / NAS exits and gets an
// explicit explanation.
func (s *Server) qrErrorMessage(name string, err error) string {
	raw := err.Error()
	if errors.Is(err, platform.ErrRateLimited) || strings.Contains(raw, "-462") {
		if name == "netease" {
			return "当前出口 IP 被网易风控（-462），暂时无法生成/轮询二维码。请稍后重试，或在其他网络下登录后改用 Cookie 导入。"
		}
		return "平台限流或风控，请稍后重试。"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "连接平台超时，请稍后重试。"
	}
	return s.redact(name, raw)
}

// qrImageDataURL returns a browser-renderable data: URL for the plugin's QR
// image. A remote URL is never handed to the browser: if the plugin only gave
// the login URL, the PNG is rendered here.
func qrImageDataURL(img platform.QRLoginImage) (string, error) {
	if len(img.PNG) > 0 {
		return "data:image/png;base64," + base64.StdEncoding.EncodeToString(img.PNG), nil
	}
	if b := strings.TrimSpace(img.Base64); b != "" {
		if strings.HasPrefix(b, "data:image/") {
			return b, nil
		}
		if raw, err := base64.StdEncoding.DecodeString(b); err == nil && len(raw) > 0 {
			return "data:image/png;base64," + b, nil
		}
	}
	if u := strings.TrimSpace(img.URL); u != "" {
		png, err := qrcode.Encode(u, qrcode.Medium, 320)
		if err != nil {
			return "", err
		}
		return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
	}
	return "", errors.New("plugin returned no QR image")
}

// qrProvider resolves {platform} to a QR-capable plugin, writing the error
// response itself when it cannot.
func (s *Server) qrProvider(w http.ResponseWriter, r *http.Request) (string, platform.QRLoginProvider, bool) {
	name, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return "", nil, false
	}
	provider, ok := supportsQR(s.opts.Platforms.Get(name))
	if !ok {
		writeError(w, http.StatusConflict, "not_supported", name+" does not support QR login")
		return "", nil, false
	}
	return name, provider, true
}

// supportsQR reports whether plat can do QR login: it implements the provider
// and, when it advertises login methods, lists "qr".
func supportsQR(plat platform.Platform) (platform.QRLoginProvider, bool) {
	provider, ok := plat.(platform.QRLoginProvider)
	if !ok {
		return nil, false
	}
	if lp, ok := plat.(platform.LoginMethodProvider); ok {
		if !slices.Contains(lp.SupportedLoginMethods(), "qr") {
			return nil, false
		}
	}
	return provider, true
}

func (s *Server) handleQRStart(w http.ResponseWriter, r *http.Request) {
	name, provider, ok := s.qrProvider(w, r)
	if !ok {
		return
	}
	// One active session per platform: the previous one (if still running)
	// is cancelled before the plugin is asked for a new code, since some
	// plugins (kugou) share a single poller.
	s.qr.mu.Lock()
	prev := s.qr.sessions[name]
	s.qr.mu.Unlock()
	if prev != nil {
		s.qr.cancelSession(prev, "已被新的二维码替换")
	}

	startCtx, cancelStart := context.WithTimeout(r.Context(), qrStartTimeout)
	plugin, err := provider.StartQRLogin(startCtx)
	cancelStart()
	if err == nil && plugin == nil {
		err = errors.New("plugin returned no QR session")
	}
	var image string
	if err == nil {
		image, err = qrImageDataURL(plugin.Image)
	}
	if err != nil {
		if plugin != nil && plugin.CancelID != "" {
			_ = provider.CancelQRLogin(context.Background(), plugin.CancelID)
		}
		msg := s.qrErrorMessage(name, err)
		s.audit(r, roleAdmin, "account.qr_start", name, map[string]any{"error": msg}, false)
		status, code := platformErrorStatus(err)
		if strings.Contains(err.Error(), "-462") {
			status, code = http.StatusTooManyRequests, "platform_rate_limited"
		}
		writeError(w, status, code, msg)
		return
	}

	lifetime := plugin.Timeout
	if lifetime <= 0 {
		lifetime = qrDefaultLifetime
	}
	lifetime = min(lifetime, s.qr.maxLifetime)
	id, err := randomToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "generate session id")
		return
	}
	ctx, cancel := context.WithTimeout(s.qr.baseCtx, lifetime)
	q := &qrSession{
		id:        id,
		platform:  name,
		cancelID:  plugin.CancelID,
		provider:  provider,
		plugin:    plugin,
		expiresAt: s.opts.Now().Add(lifetime).UTC(),
		ip:        s.clientIP(r),
		cancel:    cancel,
		done:      make(chan struct{}),
		state:     qrStateWaiting,
		message:   qrDefaultMessages[qrStateWaiting],
	}
	if displaced := s.qr.replace(name, q); displaced != nil && displaced != prev {
		// A concurrent start slipped in between; last one wins.
		go s.qr.cancelSession(displaced, "已被新的二维码替换")
	}
	s.qr.wg.Add(1)
	go s.runQR(ctx, q)
	s.logInfo("qr login started", "platform", name, "session", id[:8], "lifetime", lifetime.String())

	s.audit(r, roleAdmin, "account.qr_start", name, map[string]any{"session": id[:8]}, true)
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": id,
		"image":      image,
		"caption":    s.redact(name, strings.TrimSpace(plugin.Caption)),
		"expires_at": q.expiresAt,
		"state":      qrStateWaiting,
		"message":    qrDefaultMessages[qrStateWaiting],
	})
}

// runQR drives the plugin's Poll until it reports a final state, the
// lifetime elapses, the session is cancelled or the server closes.
func (s *Server) runQR(ctx context.Context, q *qrSession) {
	defer s.qr.wg.Done()
	defer close(q.done)
	defer q.cancel()

	if q.plugin.Poll != nil {
		q.plugin.Poll(ctx, func(update platform.QRLoginUpdate, err error) {
			if err != nil {
				switch {
				case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
					s.qrTransition(q, qrStateExpired, "二维码已过期", "")
				case errors.Is(err, context.Canceled) || ctx.Err() != nil:
					s.qrTransition(q, qrStateCanceled, qrDefaultMessages[qrStateCanceled], "")
				default:
					msg := s.qrErrorMessage(q.platform, err)
					s.logWarn("qr login poll error", "platform", q.platform, "session", q.id[:8], "error", s.redact(q.platform, err.Error()))
					s.qrTransition(q, qrStateFailed, msg, "")
				}
				return
			}
			state := qrStateFrom(update)
			msg := strings.TrimSpace(update.Message)
			if msg == "" {
				msg = qrDefaultMessages[state]
			}
			s.qrTransition(q, state, s.redact(q.platform, msg), update.State)
		})
	} else {
		<-ctx.Done()
	}

	// Poll returned without a final state: decide why.
	if st, _ := q.snapshot(); !qrFinal(st) {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			q.set(qrStateExpired, "二维码已过期")
		case ctx.Err() != nil:
			q.set(qrStateCanceled, qrDefaultMessages[qrStateCanceled])
		default:
			q.set(qrStateFailed, "二维码轮询意外结束")
		}
	}
	// Make sure the plugin's own poller is stopped too.
	if q.cancelID != "" {
		cctx, cancel := context.WithTimeout(context.Background(), qrCancelTimeout)
		_ = q.provider.CancelQRLogin(cctx, q.cancelID)
		cancel()
	}
	st, msg := q.snapshot()
	s.logInfo("qr login finished", "platform", q.platform, "session", q.id[:8], "state", st)
	s.auditAsync(q.ip, "account.qr_login", q.platform, map[string]any{"session": q.id[:8], "state": st, "message": msg}, st == qrStateSuccess)
}

// qrTransition records a state change and logs it (platform text is already
// redacted; no cookies or tokens reach the log).
func (s *Server) qrTransition(q *qrSession, state, message, pluginState string) {
	if q.set(state, message) {
		s.logInfo("qr login state", "platform", q.platform, "session", q.id[:8], "state", state, "plugin_state", pluginState, "message", message)
	}
}

// auditAsync writes an audit entry from a background goroutine (no request).
func (s *Server) auditAsync(ip, action, target string, detail any, success bool) {
	if s.opts.Store == nil {
		return
	}
	entry := &db.WebAuditLogModel{CreatedAt: s.opts.Now(), Actor: roleAdmin, Action: action, Target: target, IP: ip, Success: success}
	if b, err := json.Marshal(detail); err == nil {
		entry.Detail = string(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.opts.Store.AppendWebAudit(ctx, entry); err != nil {
		s.logWarn("failed to write web audit entry", "action", action, "error", err)
	}
}

func (s *Server) handleQRStatus(w http.ResponseWriter, r *http.Request) {
	name, _, ok := s.qrProvider(w, r)
	if !ok {
		return
	}
	q := s.qr.get(name, r.PathValue("session_id"))
	if q == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such QR login session")
		return
	}
	state, msg := q.snapshot()
	out := map[string]any{"state": state, "message": msg, "expires_at": q.expiresAt}
	if state == qrStateSuccess {
		out["account"] = s.buildAccount(r.Context(), name)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleQRCancel(w http.ResponseWriter, r *http.Request) {
	name, _, ok := s.qrProvider(w, r)
	if !ok {
		return
	}
	q := s.qr.get(name, r.PathValue("session_id"))
	if q == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such QR login session")
		return
	}
	s.qr.cancelSession(q, qrDefaultMessages[qrStateCanceled])
	state, msg := q.snapshot()
	s.audit(r, roleAdmin, "account.qr_cancel", name, map[string]any{"session": q.id[:8], "state": state}, true)
	writeJSON(w, http.StatusOK, map[string]any{"state": state, "message": msg})
}
