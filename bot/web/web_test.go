package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/config"
	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/httpproxy"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/liuran001/MusicBot-Go/bot/platform/registry"
	"golang.org/x/crypto/bcrypt"
	gormlogger "gorm.io/gorm/logger"
)

const (
	testAdminPassword    = "admin-pass-123"
	testListenerPassword = "listener-pass-456"
	testAPIKey           = "listener-api-key-0123456789abcdef"
	storedCookie         = "MUSIC_U=SECRETCOOKIEVALUE_abcdef123456"
)

// ---- fakes ----

type fakeConfig struct {
	mu      sync.Mutex
	values  map[string]string
	plugins map[string]config.PluginConfig
}

func (c *fakeConfig) GetString(k string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values[k]
}

func (c *fakeConfig) GetInt(k string) int {
	n, _ := strconv.Atoi(c.GetString(k))
	return n
}

func (c *fakeConfig) GetBool(k string) bool {
	b, _ := strconv.ParseBool(c.GetString(k))
	return b
}

func (c *fakeConfig) GetPluginConfig(name string) (config.PluginConfig, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.plugins[name]
	if !ok {
		return nil, false
	}
	cp := make(config.PluginConfig, len(p))
	for k, v := range p {
		cp[k] = v
	}
	return cp, true
}

func (c *fakeConfig) SetGlobalKeys(pairs map[string]string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range pairs {
		c.values[k] = v
	}
	return nil
}

type fakePlatform struct {
	name     string
	info     func() *platform.DownloadInfo
	tracks   []platform.Track
	imported string
}

func (f *fakePlatform) Name() string              { return f.name }
func (f *fakePlatform) SupportsDownload() bool    { return true }
func (f *fakePlatform) SupportsSearch() bool      { return true }
func (f *fakePlatform) SupportsLyrics() bool      { return false }
func (f *fakePlatform) SupportsRecognition() bool { return false }
func (f *fakePlatform) Capabilities() platform.Capabilities {
	return platform.Capabilities{Download: true, Search: true}
}

func (f *fakePlatform) GetDownloadInfo(ctx context.Context, id string, q platform.Quality) (*platform.DownloadInfo, error) {
	if id == "missing" {
		return nil, platform.NewNotFoundError(f.name, "track", id)
	}
	return f.info(), nil
}

func (f *fakePlatform) Search(ctx context.Context, q string, limit int) ([]platform.Track, error) {
	return f.tracks, nil
}

func (f *fakePlatform) GetLyrics(context.Context, string) (*platform.Lyrics, error) {
	return nil, platform.ErrUnsupported
}

func (f *fakePlatform) RecognizeAudio(context.Context, io.Reader) (*platform.Track, error) {
	return nil, platform.ErrUnsupported
}

func (f *fakePlatform) GetTrack(ctx context.Context, id string) (*platform.Track, error) {
	return &platform.Track{ID: id, Platform: f.name, Title: "T" + id}, nil
}

func (f *fakePlatform) GetArtist(context.Context, string) (*platform.Artist, error) {
	return nil, platform.ErrUnsupported
}

func (f *fakePlatform) GetAlbum(context.Context, string) (*platform.Album, error) {
	return nil, platform.ErrUnsupported
}

func (f *fakePlatform) GetPlaylist(context.Context, string) (*platform.Playlist, error) {
	return nil, platform.ErrUnsupported
}

// fakeAccountPlatform also exposes account management, and deliberately
// echoes its cookie in status and import messages to prove redaction.
type fakeAccountPlatform struct {
	*fakePlatform
	cfg *fakeConfig
}

func (f *fakeAccountPlatform) AccountStatus(context.Context) (platform.AccountStatus, error) {
	return platform.AccountStatus{LoggedIn: true, Nickname: "rio", Summary: "cookie=" + storedCookie}, nil
}

func (f *fakeAccountPlatform) ImportCookie(ctx context.Context, raw string) (platform.CookieImportResult, error) {
	f.imported = raw
	f.cfg.mu.Lock()
	f.cfg.plugins[f.name]["cookie"] = raw
	f.cfg.mu.Unlock()
	return platform.CookieImportResult{Updated: true, Message: "imported " + raw}, nil
}

func (f *fakeAccountPlatform) CheckCookie(context.Context) (platform.CookieCheckResult, error) {
	return platform.CookieCheckResult{OK: true, Message: "ok"}, nil
}

// ---- harness ----

type harness struct {
	t        *testing.T
	srv      *Server
	ts       *httptest.Server
	cfg      *fakeConfig
	store    *db.Repository
	now      time.Time
	envLock  map[string]bool
	upstream *httptest.Server
	content  []byte
	ranges   []string
	rangesMu sync.Mutex
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	repo, err := db.NewSQLiteRepository(filepath.Join(dir, "cache.db"), filepath.Join(dir, "data.db"), gormlogger.Discard)
	if err != nil {
		t.Fatalf("repo: %v", err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(testAdminPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		t:       t,
		store:   repo,
		now:     time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC),
		envLock: map[string]bool{},
		content: []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"),
	}
	h.cfg = &fakeConfig{
		values: map[string]string{
			"AdminPasswordHash":      string(hash),
			"ListenerPassword":       testListenerPassword,
			"ListenerAPIKey":         testAPIKey,
			"OnlinePlayQuality":      "high",
			"WebDefaultQuality":      "lossless",
			"DefaultPlatform":        "fakedirect",
			"SearchFallbackPlatform": "fakedirect",
			"LibraryConcurrency":     "2",
			"LibraryWriteLRC":        "true",
		},
		plugins: map[string]config.PluginConfig{
			"fakedirect": {"cookie": storedCookie, "region": "cn"},
		},
	}

	h.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Referer") != "https://fake.example/" {
			http.Error(w, "referer required", http.StatusForbidden)
			return
		}
		h.rangesMu.Lock()
		h.ranges = append(h.ranges, r.Header.Get("Range"))
		h.rangesMu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/chunked") {
			rng := r.Header.Get("Range")
			if rng == "" || strings.HasSuffix(rng, "-") {
				http.Error(w, "bounded range required", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "a.mp3", time.Time{}, bytes.NewReader(h.content))
	}))
	t.Cleanup(h.upstream.Close)

	mgr := platform.NewManagerWithRegistry(registry.New())
	direct := &fakePlatform{
		name: "fakedirect",
		info: func() *platform.DownloadInfo {
			return &platform.DownloadInfo{URL: h.upstream.URL + "/direct.mp3", Format: "mp3"}
		},
		tracks: []platform.Track{{ID: "1", Title: "Song", Artists: []platform.Artist{{ID: "a", Name: "Artist"}}, Duration: 3 * time.Second}},
	}
	mgr.Register(&fakeAccountPlatform{fakePlatform: direct, cfg: h.cfg})
	mgr.Register(&fakePlatform{
		name: "fakereferer",
		info: func() *platform.DownloadInfo {
			return &platform.DownloadInfo{URL: h.upstream.URL + "/referer.mp3", Format: "mp3", Headers: map[string]string{"Referer": "https://fake.example/"}}
		},
	})
	mgr.Register(&fakePlatform{
		name: "fakechunked",
		info: func() *platform.DownloadInfo {
			return &platform.DownloadInfo{URL: h.upstream.URL + "/chunked", Format: "m4a", MaxChunkSize: 7, Headers: map[string]string{"Referer": "https://fake.example/"}}
		},
	})
	mgr.Register(&fakePlatform{
		name: "fakedecrypt",
		info: func() *platform.DownloadInfo {
			return &platform.DownloadInfo{URL: "https://cdn.example/enc", Downloader: func(context.Context, *platform.DownloadInfo, string, func(int64, int64)) (int64, error) {
				return 0, nil
			}}
		},
	})
	mgr.Register(&fakePlatform{name: "applemusic", info: func() *platform.DownloadInfo { return &platform.DownloadInfo{URL: "https://x/"} }})

	h.srv = New(Options{
		Config:    h.cfg,
		Platforms: mgr,
		Store:     repo,
		Version:   "test",
		EnvLocked: func(k string) bool { return h.envLock[k] },
		Now:       func() time.Time { return h.now },
	})
	h.ts = httptest.NewServer(h.srv.Handler())
	t.Cleanup(h.ts.Close)
	return h
}

type session struct {
	cookie *http.Cookie
	csrf   string
}

func (h *harness) do(method, path string, body any, hdr map[string]string, s *session) *http.Response {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, h.ts.URL+path, rd)
	if err != nil {
		h.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if s != nil {
		req.AddCookie(s.cookie)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func errorCode(t *testing.T, body string) string {
	t.Helper()
	var v struct {
		Error apiError `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &v)
	return v.Error.Code
}

func (h *harness) login(password string) *session {
	h.t.Helper()
	resp := h.do("POST", "/api/auth/login", map[string]string{"password": password}, nil, nil)
	body := readBody(h.t, resp)
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("login: %d %s", resp.StatusCode, body)
	}
	var v struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal([]byte(body), &v)
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName {
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				h.t.Fatalf("session cookie must be HttpOnly + SameSite=Lax: %+v", c)
			}
			return &session{cookie: c, csrf: v.CSRF}
		}
	}
	h.t.Fatal("no session cookie")
	return nil
}

func expectStatus(t *testing.T, resp *http.Response, want int, wantCode string) string {
	t.Helper()
	body := readBody(t, resp)
	if resp.StatusCode != want {
		t.Fatalf("status = %d, want %d; body=%s", resp.StatusCode, want, body)
	}
	if wantCode != "" {
		if got := errorCode(t, body); got != wantCode {
			t.Fatalf("error code = %q, want %q; body=%s", got, wantCode, body)
		}
	}
	return body
}

// ---- tests ----

func TestUnauthenticatedIs401(t *testing.T) {
	h := newHarness(t)
	for _, p := range []string{"/api/search?q=x", "/api/auth/me", "/api/play/fakedirect/1", "/api/admin/accounts", "/api/admin/settings"} {
		expectStatus(t, h.do("GET", p, nil, nil, nil), http.StatusUnauthorized, "unauthorized")
	}
	expectStatus(t, h.do("GET", "/api/search?q=x", nil, map[string]string{"X-API-Key": "wrong"}, nil), http.StatusUnauthorized, "unauthorized")
	expectStatus(t, h.do("GET", "/api/health", nil, nil, nil), http.StatusOK, "")
}

func TestListenerCredentialsCannotReachAdmin(t *testing.T) {
	h := newHarness(t)
	key := map[string]string{"X-API-Key": testAPIKey}
	expectStatus(t, h.do("GET", "/api/admin/accounts", nil, key, nil), http.StatusForbidden, "forbidden")
	expectStatus(t, h.do("GET", "/api/admin/accounts", nil, map[string]string{"Authorization": "Bearer " + testAPIKey}, nil), http.StatusForbidden, "forbidden")
	expectStatus(t, h.do("GET", "/api/search?q=x", nil, key, nil), http.StatusOK, "")

	// An API key wins over an admin cookie: it never escalates.
	admin := h.login(testAdminPassword)
	expectStatus(t, h.do("GET", "/api/admin/accounts", nil, key, admin), http.StatusForbidden, "forbidden")

	listener := h.login(testListenerPassword)
	expectStatus(t, h.do("GET", "/api/admin/settings", nil, nil, listener), http.StatusForbidden, "forbidden")
	expectStatus(t, h.do("GET", "/api/search?q=x", nil, nil, listener), http.StatusOK, "")

	// ?key= only on playback routes.
	expectStatus(t, h.do("GET", "/api/search?q=x&key="+testAPIKey, nil, nil, nil), http.StatusUnauthorized, "unauthorized")
	resp := h.do("GET", "/api/play/fakedirect/1?key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusFound, "")
}

func TestCSRFRequiredForStateChanges(t *testing.T) {
	h := newHarness(t)
	admin := h.login(testAdminPassword)
	patch := map[string]any{"values": map[string]any{"OnlinePlayQuality": "lossless"}}

	expectStatus(t, h.do("PATCH", "/api/admin/settings", patch, nil, admin), http.StatusForbidden, "csrf_failed")
	expectStatus(t, h.do("PATCH", "/api/admin/settings", patch, map[string]string{csrfHeader: "nope"}, admin), http.StatusForbidden, "csrf_failed")
	expectStatus(t, h.do("PATCH", "/api/admin/settings", patch, map[string]string{csrfHeader: admin.csrf, "Origin": "https://evil.example"}, admin), http.StatusForbidden, "csrf_failed")
	expectStatus(t, h.do("POST", "/api/auth/logout", nil, nil, admin), http.StatusForbidden, "csrf_failed")

	body := expectStatus(t, h.do("PATCH", "/api/admin/settings", patch, map[string]string{csrfHeader: admin.csrf}, admin), http.StatusOK, "")
	if !strings.Contains(body, `"OnlinePlayQuality":"lossless"`) || h.cfg.GetString("OnlinePlayQuality") != "lossless" {
		t.Fatalf("setting not applied: %s", body)
	}
}

func TestLoginRateLimit(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < 5; i++ {
		expectStatus(t, h.do("POST", "/api/auth/login", map[string]string{"password": "wrong"}, nil, nil), http.StatusUnauthorized, "invalid_credentials")
	}
	resp := h.do("POST", "/api/auth/login", map[string]string{"password": testAdminPassword}, nil, nil)
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("missing Retry-After")
	}
	body := expectStatus(t, resp, http.StatusTooManyRequests, "rate_limited")
	var limited struct {
		RetryAfter int `json:"retry_after_seconds"`
	}
	_ = json.Unmarshal([]byte(body), &limited)
	if strconv.Itoa(limited.RetryAfter) != resp.Header.Get("Retry-After") || limited.RetryAfter <= 0 || strings.Contains(body, `"retry_after":`) {
		t.Fatalf("retry_after_seconds = %d, header %q", limited.RetryAfter, resp.Header.Get("Retry-After"))
	}

	h.now = h.now.Add(16 * time.Minute)
	h.login(testAdminPassword)

	// Failed attempts are audited.
	entries, err := h.store.ListWebAudit(context.Background(), 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	for _, e := range entries {
		if e.Action == "auth.login_failed" {
			failed++
		}
	}
	if failed != 5 {
		t.Fatalf("audited failures = %d, want 5", failed)
	}
}

func TestAccountsNeverReturnStoredCookie(t *testing.T) {
	h := newHarness(t)
	admin := h.login(testAdminPassword)
	secret := "SECRETCOOKIEVALUE_abcdef123456"

	body := expectStatus(t, h.do("GET", "/api/admin/accounts", nil, nil, admin), http.StatusOK, "")
	if strings.Contains(body, secret) || strings.Contains(body, storedCookie) {
		t.Fatalf("accounts response leaked the cookie: %s", body)
	}
	if !strings.Contains(body, "••••3456") || !strings.Contains(body, `"can_import_cookie":true`) {
		t.Fatalf("expected masked credential: %s", body)
	}
	if strings.Contains(body, `"key":"region"`) {
		t.Fatalf("non-secret key listed as credential: %s", body)
	}

	newCookie := "MUSIC_U=NEWSECRET_zyxwvutsrq987654"
	hdr := map[string]string{csrfHeader: admin.csrf}
	body = expectStatus(t, h.do("POST", "/api/admin/accounts/fakedirect/cookie", map[string]string{"cookie": newCookie}, hdr, admin), http.StatusOK, "")
	if strings.Contains(body, "NEWSECRET") || strings.Contains(body, secret) {
		t.Fatalf("cookie import response leaked the cookie: %s", body)
	}
	if !strings.Contains(body, "••••7654") {
		t.Fatalf("expected re-masked credential after import: %s", body)
	}

	audit := expectStatus(t, h.do("GET", "/api/admin/audit", nil, nil, admin), http.StatusOK, "")
	if strings.Contains(audit, "NEWSECRET") || strings.Contains(audit, secret) {
		t.Fatalf("audit leaked the cookie: %s", audit)
	}
	if !strings.Contains(audit, "account.cookie_import") || !strings.Contains(audit, "auth.login") {
		t.Fatalf("audit missing entries: %s", audit)
	}
}

func TestPlayDirectRedirect(t *testing.T) {
	h := newHarness(t)
	l := h.login(testListenerPassword)
	resp := h.do("GET", "/api/play/fakedirect/1", nil, nil, l)
	expectStatus(t, resp, http.StatusFound, "")
	if loc := resp.Header.Get("Location"); loc != h.upstream.URL+"/direct.mp3" {
		t.Fatalf("Location = %q", loc)
	}
	if resp.Header.Get(playModeHeader) != "direct" {
		t.Fatalf("play mode = %q", resp.Header.Get(playModeHeader))
	}
	expectStatus(t, h.do("GET", "/api/play/fakedirect/missing", nil, nil, l), http.StatusNotFound, "not_found")
	expectStatus(t, h.do("GET", "/api/play/nope/1", nil, nil, l), http.StatusNotFound, "not_found")
	expectStatus(t, h.do("GET", "/api/play/fakedirect/1?quality=bogus", nil, nil, l), http.StatusBadRequest, "bad_request")
}

func TestPlayProxyPassesRangeAndHeaders(t *testing.T) {
	h := newHarness(t)
	l := h.login(testListenerPassword)
	resp := h.do("GET", "/api/play/fakereferer/1", nil, map[string]string{"Range": "bytes=10-19"}, l)
	body := expectStatus(t, resp, http.StatusPartialContent, "")
	if body != string(h.content[10:20]) {
		t.Fatalf("body = %q", body)
	}
	if cr := resp.Header.Get("Content-Range"); cr != fmt.Sprintf("bytes 10-19/%d", len(h.content)) {
		t.Fatalf("Content-Range = %q", cr)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/mpeg" {
		t.Fatalf("Content-Type = %q (octet-stream should be replaced by format)", ct)
	}
	if resp.Header.Get(playModeHeader) != "proxy" {
		t.Fatalf("play mode = %q", resp.Header.Get(playModeHeader))
	}

	// ?proxy=1 forces the proxy even for a direct source; the fake CDN
	// demands a Referer the direct source does not send, so expect 502.
	expectStatus(t, h.do("GET", "/api/play/fakedirect/1?proxy=1", nil, nil, l), http.StatusBadGateway, "upstream_error")
}

func TestPlayChunkedSource(t *testing.T) {
	h := newHarness(t)
	l := h.login(testListenerPassword)
	resp := h.do("GET", "/api/play/fakechunked/1", nil, nil, l)
	body := expectStatus(t, resp, http.StatusOK, "")
	if body != string(h.content) {
		t.Fatalf("body = %q", body)
	}
	for _, r := range h.ranges {
		if r == "" || strings.HasSuffix(r, "-") {
			t.Fatalf("unbounded upstream range %q", r)
		}
	}
	resp = h.do("GET", "/api/play/fakechunked/1", nil, map[string]string{"Range": "bytes=50-"}, l)
	body = expectStatus(t, resp, http.StatusPartialContent, "")
	if body != string(h.content[50:]) {
		t.Fatalf("ranged body = %q", body)
	}
}

func TestPlayRefusesDRMAndCustomDownloaders(t *testing.T) {
	h := newHarness(t)
	l := h.login(testListenerPassword)
	body := expectStatus(t, h.do("GET", "/api/play/applemusic/1", nil, nil, l), http.StatusConflict, "drm_download_required")
	if !strings.Contains(body, `"track_id":"1"`) {
		t.Fatalf("409 must carry track_id: %s", body)
	}
	expectStatus(t, h.do("GET", "/api/play/fakedecrypt/1", nil, nil, l), http.StatusConflict, "download_required")
}

func TestLogoutInvalidatesSession(t *testing.T) {
	h := newHarness(t)
	s := h.login(testListenerPassword)
	expectStatus(t, h.do("GET", "/api/auth/me", nil, nil, s), http.StatusOK, "")
	resp := h.do("POST", "/api/auth/logout", nil, map[string]string{csrfHeader: s.csrf}, s)
	expectStatus(t, resp, http.StatusNoContent, "")
	expectStatus(t, h.do("GET", "/api/auth/me", nil, nil, s), http.StatusUnauthorized, "unauthorized")
}

func TestSessionExpires(t *testing.T) {
	h := newHarness(t)
	s := h.login(testAdminPassword)
	h.now = h.now.Add(adminSessionTTL + time.Minute)
	expectStatus(t, h.do("GET", "/api/auth/me", nil, nil, s), http.StatusUnauthorized, "unauthorized")
}

func TestSettingsValidation(t *testing.T) {
	h := newHarness(t)
	admin := h.login(testAdminPassword)
	hdr := map[string]string{csrfHeader: admin.csrf}
	patch := func(v map[string]any) *http.Response {
		return h.do("PATCH", "/api/admin/settings", map[string]any{"values": v}, hdr, admin)
	}
	expectStatus(t, patch(map[string]any{"ListenerAPIKey": "x"}), http.StatusBadRequest, "bad_request")
	expectStatus(t, patch(map[string]any{"OnlinePlayQuality": "ultra"}), http.StatusBadRequest, "bad_request")
	expectStatus(t, patch(map[string]any{"LibraryConcurrency": 99}), http.StatusBadRequest, "bad_request")
	expectStatus(t, patch(map[string]any{"DefaultPlatform": "nope"}), http.StatusBadRequest, "bad_request")
	h.envLock["WebDefaultQuality"] = true
	expectStatus(t, patch(map[string]any{"WebDefaultQuality": "hires"}), http.StatusConflict, "setting_env_locked")

	body := expectStatus(t, h.do("GET", "/api/admin/settings", nil, nil, admin), http.StatusOK, "")
	if strings.Contains(body, testAPIKey) || strings.Contains(body, "$2a$") {
		t.Fatalf("settings leaked a secret: %s", body)
	}
}

func TestSearchAndResolve(t *testing.T) {
	h := newHarness(t)
	key := map[string]string{"X-API-Key": testAPIKey}
	body := expectStatus(t, h.do("GET", "/api/search?q=song&platform=fakedirect", nil, key, nil), http.StatusOK, "")
	if !strings.Contains(body, `"title":"Song"`) || !strings.Contains(body, `"duration_ms":3000`) {
		t.Fatalf("search body: %s", body)
	}
	body = expectStatus(t, h.do("GET", "/api/search?q=song", nil, key, nil), http.StatusOK, "")
	if !strings.HasPrefix(strings.SplitN(body, `"results":[`, 2)[1], `{"platform":"fakedirect"`) {
		t.Fatalf("default platform should come first: %s", body)
	}
	expectStatus(t, h.do("GET", "/api/search?q=x&platform=bogus", nil, key, nil), http.StatusBadRequest, "bad_request")
	body = expectStatus(t, h.do("GET", "/api/resolve?q=fakedirect+42", nil, key, nil), http.StatusOK, "")
	if !strings.Contains(body, `"track_id"`) {
		t.Fatalf("resolve body: %s", body)
	}
}

func TestParseSingleRange(t *testing.T) {
	cases := []struct {
		h           string
		start, end  int64
		partial, ok bool
	}{
		{"", 0, 99, false, true},
		{"bytes=0-9", 0, 9, true, true},
		{"bytes=90-", 90, 99, true, true},
		{"bytes=-10", 90, 99, true, true},
		{"bytes=95-200", 95, 99, true, true},
		{"bytes=100-", 0, 0, false, false},
		{"bytes=0-1,5-6", 0, 99, false, true},
		{"items=0-1", 0, 99, false, true},
	}
	for _, c := range cases {
		s, e, p, ok := parseSingleRange(c.h, 100)
		if s != c.start || e != c.end || p != c.partial || ok != c.ok {
			t.Errorf("%q: got %d-%d partial=%v ok=%v", c.h, s, e, p, ok)
		}
	}
}

func TestMaskSecret(t *testing.T) {
	if m := maskSecret("k", "YOUR_MUSIC_U_COOKIE"); m.Configured {
		t.Fatal("placeholder counted as configured")
	}
	if m := maskSecret("k", "short"); m.Masked != "••••" {
		t.Fatalf("short secret masked as %q", m.Masked)
	}
	if m := maskSecret("k", "`abcdefghijklmnopqrstuvwxyz`"); m.Masked != "••••wxyz" {
		t.Fatalf("got %q", m.Masked)
	}
}

func (c *fakeConfig) PersistPluginConfig(plugin string, pairs map[string]string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.plugins[plugin] == nil {
		c.plugins[plugin] = config.PluginConfig{}
	}
	for k, v := range pairs {
		c.plugins[plugin][k] = v
	}
	return nil
}

func (c *fakeConfig) pluginStr(plugin, key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.plugins[plugin][key]
	if !ok {
		return "", false
	}
	return strings.TrimSpace(fmt.Sprint(v)), true
}

// ResolveAPIProxyConfig mirrors config.Config (proxy_mode + api_proxy_*).
func (c *fakeConfig) ResolveAPIProxyConfig(plugin string) httpproxy.Config {
	global := httpproxy.Config{Enabled: c.GetBool("ApiProxyEnabled"), Type: c.GetString("ApiProxyType"), Host: c.GetString("ApiProxyHost"), Port: c.GetInt("ApiProxyPort"), Auth: c.GetString("ApiProxyAuth")}.Normalized()
	mode, _ := c.pluginStr(plugin, "proxy_mode")
	switch mode {
	case "direct":
		return httpproxy.Config{}
	case "custom":
		typ, _ := c.pluginStr(plugin, "api_proxy_type")
		host, _ := c.pluginStr(plugin, "api_proxy_host")
		port, _ := c.pluginStr(plugin, "api_proxy_port")
		auth, _ := c.pluginStr(plugin, "api_proxy_auth")
		p, _ := strconv.Atoi(port)
		return httpproxy.Config{Enabled: true, Type: typ, Host: host, Port: p, Auth: auth}.Normalized()
	}
	return global
}

func (c *fakeConfig) ResolveDownloadProxy(plugin string) string {
	global := c.GetString("DownloadProxy")
	v, _ := c.pluginStr(plugin, "download_proxy")
	switch v {
	case "", "global":
		return global
	case "direct":
		return ""
	case "api":
		pc := c.ResolveAPIProxyConfig(plugin)
		if !pc.EnabledAndReady() {
			return ""
		}
		return pc.URLString()
	}
	return v
}
