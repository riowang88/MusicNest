package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/config"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

const qrSecret = "QRSECRETTOKEN_9f8e7d6c5b4a"

// fakeQRPlatform implements QRLoginProvider. Tests push updates through
// updates; Poll exits when its context ends (as the real plugins do).
type fakeQRPlatform struct {
	*fakePlatform
	mu        sync.Mutex
	startErr  error
	timeout   time.Duration
	updates   chan platform.QRLoginUpdate
	cancels   []string
	polling   int
	loggedIn  bool
	imageMode string // "png" | "url"
}

func (f *fakeQRPlatform) SupportedLoginMethods() []string { return []string{"qr", "cookie"} }

func (f *fakeQRPlatform) AccountStatus(context.Context) (platform.AccountStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return platform.AccountStatus{LoggedIn: f.loggedIn, Nickname: "qr-user", Summary: "token=" + qrSecret}, nil
}

func (f *fakeQRPlatform) StartQRLogin(ctx context.Context) (*platform.QRLoginSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.updates = make(chan platform.QRLoginUpdate, 8)
	updates := f.updates
	img := platform.QRLoginImage{URL: "https://login.fake.example/qr?key=abc"}
	if f.imageMode == "png" {
		img.PNG = []byte("\x89PNG fake")
	}
	return &platform.QRLoginSession{
		Platform: f.name,
		Image:    img,
		CancelID: "fake-cancel",
		Caption:  "scan me; cookie=" + qrSecret,
		Timeout:  f.timeout,
		Poll: func(ctx context.Context, onUpdate func(platform.QRLoginUpdate, error)) {
			f.mu.Lock()
			f.polling++
			f.mu.Unlock()
			defer func() {
				f.mu.Lock()
				f.polling--
				f.mu.Unlock()
			}()
			for {
				select {
				case <-ctx.Done():
					onUpdate(platform.QRLoginUpdate{}, ctx.Err())
					return
				case u := <-updates:
					if u.State == "success" {
						f.mu.Lock()
						f.loggedIn = true
						f.mu.Unlock()
					}
					onUpdate(u, nil)
					if u.Final {
						return
					}
				}
			}
		},
	}, nil
}

func (f *fakeQRPlatform) CancelQRLogin(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, id)
	return nil
}

func (f *fakeQRPlatform) push(u platform.QRLoginUpdate) {
	f.mu.Lock()
	ch := f.updates
	f.mu.Unlock()
	ch <- u
}

func (f *fakeQRPlatform) pollers() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.polling
}

func newQRHarness(t *testing.T) (*harness, *fakeQRPlatform) {
	h := newHarness(t)
	fq := &fakeQRPlatform{fakePlatform: &fakePlatform{name: "fakeqr"}, timeout: time.Minute, imageMode: "url"}
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(fq)
	h.cfg.mu.Lock()
	h.cfg.plugins["fakeqr"] = config.PluginConfig{"cookie": qrSecret}
	h.cfg.mu.Unlock()
	t.Cleanup(func() {
		h.srv.Close()
		waitQR(t, "qr goroutines to exit", func() bool { return h.srv.qr.running() == 0 && fq.pollers() == 0 })
	})
	return h, fq
}

func waitQR(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type qrStartResp struct {
	SessionID string    `json:"session_id"`
	Image     string    `json:"image"`
	Caption   string    `json:"caption"`
	ExpiresAt time.Time `json:"expires_at"`
	State     string    `json:"state"`
}

func noSecret(t *testing.T, body string) {
	t.Helper()
	if strings.Contains(body, qrSecret) || strings.Contains(body, "SECRETCOOKIEVALUE") {
		t.Fatalf("response leaks a secret: %s", body)
	}
}

func (h *harness) qrStart(s *session, name string) qrStartResp {
	h.t.Helper()
	body := expectStatus(h.t, h.do("POST", "/api/admin/accounts/"+name+"/qr", nil, map[string]string{csrfHeader: s.csrf}, s), http.StatusOK, "")
	noSecret(h.t, body)
	var v qrStartResp
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		h.t.Fatal(err)
	}
	return v
}

func (h *harness) qrState(s *session, name, id string) (string, string) {
	h.t.Helper()
	body := expectStatus(h.t, h.do("GET", "/api/admin/accounts/"+name+"/qr/"+id, nil, nil, s), http.StatusOK, "")
	noSecret(h.t, body)
	var v struct {
		State   string          `json:"state"`
		Message string          `json:"message"`
		Account json.RawMessage `json:"account"`
	}
	_ = json.Unmarshal([]byte(body), &v)
	if v.State == qrStateSuccess && len(v.Account) == 0 {
		h.t.Fatalf("success without refreshed account: %s", body)
	}
	return v.State, v.Message
}

func (h *harness) waitQRState(s *session, name, id, want string) string {
	h.t.Helper()
	var state, msg string
	waitQR(h.t, "state "+want, func() bool {
		state, msg = h.qrState(s, name, id)
		return state == want
	})
	return msg
}

func TestQRLoginStartScannedSuccess(t *testing.T) {
	h, fq := newQRHarness(t)
	admin := h.login(testAdminPassword)

	// Accounts list advertises QR support.
	body := expectStatus(t, h.do("GET", "/api/admin/accounts", nil, nil, admin), http.StatusOK, "")
	noSecret(t, body)
	var list struct {
		Accounts []accountDTO `json:"accounts"`
	}
	_ = json.Unmarshal([]byte(body), &list)
	for _, a := range list.Accounts {
		if want := a.Platform == "fakeqr"; a.SupportsQR != want {
			t.Fatalf("%s supports_qr = %v, want %v", a.Platform, a.SupportsQR, want)
		}
	}

	start := h.qrStart(admin, "fakeqr")
	if start.SessionID == "" || start.State != qrStateWaiting || start.ExpiresAt.IsZero() {
		t.Fatalf("bad start response: %+v", start)
	}
	// Plugin gave only a URL: the server renders a PNG data URL itself.
	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(start.Image, prefix) {
		t.Fatalf("image is not a PNG data URL: %.60s", start.Image)
	}
	png, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(start.Image, prefix))
	if err != nil || !strings.HasPrefix(string(png), "\x89PNG") {
		t.Fatalf("image is not a PNG: %v", err)
	}
	if !strings.Contains(start.Caption, "[redacted]") {
		t.Fatalf("caption not redacted: %q", start.Caption)
	}

	fq.push(platform.QRLoginUpdate{State: "scanned", Message: "已扫码 token=" + qrSecret})
	msg := h.waitQRState(admin, "fakeqr", start.SessionID, qrStateScanned)
	if strings.Contains(msg, qrSecret) {
		t.Fatal("message leaks secret")
	}
	fq.push(platform.QRLoginUpdate{State: "success", Message: "登录成功", Final: true, Caption: "cookie=" + qrSecret})
	h.waitQRState(admin, "fakeqr", start.SessionID, qrStateSuccess)
	waitQR(t, "poll goroutine exit", func() bool { return h.srv.qr.running() == 0 && fq.pollers() == 0 })

	// Final state is sticky and still readable.
	if st, _ := h.qrState(admin, "fakeqr", start.SessionID); st != qrStateSuccess {
		t.Fatalf("state after finish = %s", st)
	}
	// Audit records start and the async login result, without secrets.
	audit := expectStatus(t, h.do("GET", "/api/admin/audit", nil, nil, admin), http.StatusOK, "")
	noSecret(t, audit)
	if !strings.Contains(audit, "account.qr_start") || !strings.Contains(audit, "account.qr_login") {
		t.Fatalf("audit missing qr entries: %s", audit)
	}
}

func TestQRLoginExpires(t *testing.T) {
	h, fq := newQRHarness(t)
	fq.timeout = 150 * time.Millisecond
	fq.imageMode = "png"
	admin := h.login(testAdminPassword)
	start := h.qrStart(admin, "fakeqr")
	if !strings.HasPrefix(start.Image, "data:image/png;base64,") {
		t.Fatalf("png not passed through: %.40s", start.Image)
	}
	h.waitQRState(admin, "fakeqr", start.SessionID, qrStateExpired)
	waitQR(t, "poll goroutine exit", func() bool { return h.srv.qr.running() == 0 && fq.pollers() == 0 })
}

func TestQRLoginServerCapsLifetime(t *testing.T) {
	h, fq := newQRHarness(t)
	h.srv.qr.maxLifetime = 100 * time.Millisecond
	fq.timeout = time.Hour
	admin := h.login(testAdminPassword)
	start := h.qrStart(admin, "fakeqr")
	h.waitQRState(admin, "fakeqr", start.SessionID, qrStateExpired)
}

func TestQRLoginCancel(t *testing.T) {
	h, fq := newQRHarness(t)
	admin := h.login(testAdminPassword)
	start := h.qrStart(admin, "fakeqr")
	path := "/api/admin/accounts/fakeqr/qr/" + start.SessionID

	expectStatus(t, h.do("DELETE", path, nil, nil, admin), http.StatusForbidden, "csrf_failed")
	expectStatus(t, h.do("DELETE", "/api/admin/accounts/fakeqr/qr/wrong", nil, map[string]string{csrfHeader: admin.csrf}, admin), http.StatusNotFound, "not_found")
	body := expectStatus(t, h.do("DELETE", path, nil, map[string]string{csrfHeader: admin.csrf}, admin), http.StatusOK, "")
	if !strings.Contains(body, `"state":"canceled"`) {
		t.Fatalf("cancel response: %s", body)
	}
	waitQR(t, "poll goroutine exit", func() bool { return h.srv.qr.running() == 0 && fq.pollers() == 0 })
	if st, _ := h.qrState(admin, "fakeqr", start.SessionID); st != qrStateCanceled {
		t.Fatalf("state = %s, want canceled", st)
	}
	// The async result entry records the cancel as not-successful.
	entries, err := h.store.ListWebAudit(context.Background(), 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Action == "account.qr_login" {
			found = true
			if e.Success {
				t.Fatalf("canceled qr_login audited as success: %+v", e)
			}
		}
	}
	if !found {
		t.Fatal("no account.qr_login audit entry")
	}
	fq.mu.Lock()
	cancels := append([]string{}, fq.cancels...)
	fq.mu.Unlock()
	if len(cancels) == 0 || cancels[0] != "fake-cancel" {
		t.Fatalf("CancelQRLogin not called with plugin cancel id: %v", cancels)
	}
}

func TestQRLoginOneSessionPerPlatform(t *testing.T) {
	h, fq := newQRHarness(t)
	admin := h.login(testAdminPassword)
	first := h.qrStart(admin, "fakeqr")
	second := h.qrStart(admin, "fakeqr")
	if first.SessionID == second.SessionID {
		t.Fatal("session ids reused")
	}
	// The old id is gone; only one poller runs.
	expectStatus(t, h.do("GET", "/api/admin/accounts/fakeqr/qr/"+first.SessionID, nil, nil, admin), http.StatusNotFound, "not_found")
	waitQR(t, "single poller", func() bool { return h.srv.qr.running() == 1 && fq.pollers() == 1 })
}

func TestQRLoginShutdownStopsGoroutines(t *testing.T) {
	h, fq := newQRHarness(t)
	admin := h.login(testAdminPassword)
	h.qrStart(admin, "fakeqr")
	waitQR(t, "poller running", func() bool { return fq.pollers() == 1 })
	if err := h.srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitQR(t, "goroutines to exit after shutdown", func() bool { return h.srv.qr.running() == 0 && fq.pollers() == 0 })
	done := make(chan struct{})
	go func() { h.srv.qr.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("qr WaitGroup not drained")
	}
}

func TestQRLoginAuthz(t *testing.T) {
	h, _ := newQRHarness(t)
	key := map[string]string{"X-API-Key": testAPIKey}
	expectStatus(t, h.do("POST", "/api/admin/accounts/fakeqr/qr", nil, key, nil), http.StatusForbidden, "forbidden")
	expectStatus(t, h.do("GET", "/api/admin/accounts/fakeqr/qr/x", nil, key, nil), http.StatusForbidden, "forbidden")
	expectStatus(t, h.do("DELETE", "/api/admin/accounts/fakeqr/qr/x", nil, key, nil), http.StatusForbidden, "forbidden")

	listener := h.login(testListenerPassword)
	expectStatus(t, h.do("POST", "/api/admin/accounts/fakeqr/qr", nil, map[string]string{csrfHeader: listener.csrf}, listener), http.StatusForbidden, "forbidden")

	admin := h.login(testAdminPassword)
	expectStatus(t, h.do("POST", "/api/admin/accounts/fakeqr/qr", nil, nil, admin), http.StatusForbidden, "csrf_failed")
	expectStatus(t, h.do("POST", "/api/admin/accounts/fakeqr/qr", nil, map[string]string{csrfHeader: admin.csrf, "Origin": "https://evil.example"}, admin), http.StatusForbidden, "csrf_failed")
	if h.srv.qr.running() != 0 {
		t.Fatal("rejected request started a session")
	}
	// Platforms without QR support.
	expectStatus(t, h.do("POST", "/api/admin/accounts/fakedirect/qr", nil, map[string]string{csrfHeader: admin.csrf}, admin), http.StatusConflict, "not_supported")
	expectStatus(t, h.do("POST", "/api/admin/accounts/nope/qr", nil, map[string]string{csrfHeader: admin.csrf}, admin), http.StatusNotFound, "not_found")
}

func TestQRLoginStartErrors(t *testing.T) {
	h, fq := newQRHarness(t)
	admin := h.login(testAdminPassword)
	hdr := map[string]string{csrfHeader: admin.csrf}

	fq.startErr = fmt.Errorf("netease qr key failed: code=-462")
	body := expectStatus(t, h.do("POST", "/api/admin/accounts/fakeqr/qr", nil, hdr, admin), http.StatusTooManyRequests, "platform_rate_limited")
	if !strings.Contains(body, "风控") {
		t.Fatalf("risk-control message missing: %s", body)
	}

	fq.startErr = fmt.Errorf("wrap: %w", platform.ErrRateLimited)
	expectStatus(t, h.do("POST", "/api/admin/accounts/fakeqr/qr", nil, hdr, admin), http.StatusTooManyRequests, "platform_rate_limited")

	fq.startErr = errors.New("upstream said cookie=" + qrSecret)
	body = expectStatus(t, h.do("POST", "/api/admin/accounts/fakeqr/qr", nil, hdr, admin), http.StatusBadGateway, "upstream_error")
	noSecret(t, body)
}

func TestQRStateMapping(t *testing.T) {
	cases := map[string]string{"pending": qrStateWaiting, "scanned": qrStateScanned, "success": qrStateSuccess, "expired": qrStateExpired, "cancelled": qrStateCanceled, "failed": qrStateFailed, "weird": qrStateWaiting}
	for in, want := range cases {
		if got := qrStateFrom(platform.QRLoginUpdate{State: in}); got != want {
			t.Errorf("%s -> %s, want %s", in, got, want)
		}
	}
	if got := qrStateFrom(platform.QRLoginUpdate{State: "weird", Final: true}); got != qrStateFailed {
		t.Errorf("final unknown -> %s", got)
	}
}

func TestAccountsSortedByLoginCapability(t *testing.T) {
	h, _ := newQRHarness(t)
	admin := h.login(testAdminPassword)
	body := expectStatus(t, h.do("GET", "/api/admin/accounts", nil, nil, admin), http.StatusOK, "")
	var list struct {
		Accounts []accountDTO `json:"accounts"`
	}
	_ = json.Unmarshal([]byte(body), &list)
	var names []string
	last := -1
	for _, a := range list.Accounts {
		names = append(names, a.Platform)
		g := accountGroup(a)
		if g < last {
			t.Fatalf("accounts not grouped: %v", names)
		}
		last = g
	}
	// fakeqr (QR) first, fakedirect (cookie import) second, rest by name.
	want := "fakeqr,fakedirect,applemusic,fakechunked,fakedecrypt,fakereferer"
	if strings.Join(names, ",") != want {
		t.Fatalf("order = %v, want %s", names, want)
	}
}
