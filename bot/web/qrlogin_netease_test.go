package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/liuran001/MusicBot-Go/plugins/netease"
)

// neteaseRewrite sends *.163.com requests to a fake server and everything
// else (the harness's own requests) to the real transport.
type neteaseRewrite struct {
	target *url.URL
	next   http.RoundTripper
}

func (rt neteaseRewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Hostname(), ".163.com") {
		r2 := r.Clone(r.Context())
		r2.URL.Scheme, r2.URL.Host = rt.target.Scheme, rt.target.Host
		return rt.next.RoundTrip(r2)
	}
	return rt.next.RoundTrip(r)
}

// newNeteaseQRHarness registers the REAL netease plugin; its anonymous client
// uses http.DefaultTransport, which is pointed at a fake NetEase server.
func newNeteaseQRHarness(t *testing.T, checks ...string) *harness {
	t.Helper()
	var mu sync.Mutex
	i := 0
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/weapi/login/qrcode/unikey"):
			_, _ = w.Write([]byte(`{"code":200,"unikey":"WEBKEY"}`))
		case strings.HasSuffix(r.URL.Path, "/weapi/login/qrcode/client/login"):
			mu.Lock()
			body := checks[min(i, len(checks)-1)]
			i++
			mu.Unlock()
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)
	u, _ := url.Parse(fake.URL)
	// After newHarness: server.New clones DefaultTransport as *http.Transport.
	h := newHarness(t)
	orig := http.DefaultTransport
	http.DefaultTransport = neteaseRewrite{target: u, next: orig}
	t.Cleanup(func() { http.DefaultTransport = orig })
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(netease.NewPlatform(netease.New("", false, nil), false))
	t.Cleanup(func() {
		h.srv.Close()
		waitQR(t, "qr goroutines to exit", func() bool { return h.srv.qr.running() == 0 })
	})
	return h
}

func accountLoggedIn(t *testing.T, h *harness, s *session, name string) bool {
	t.Helper()
	body := expectStatus(t, h.do("GET", "/api/admin/accounts", nil, nil, s), http.StatusOK, "")
	var list struct {
		Accounts []accountDTO `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	for _, a := range list.Accounts {
		if a.Platform == name {
			return a.Status != nil && a.Status.LoggedIn
		}
	}
	t.Fatalf("no %s account", name)
	return false
}

func TestNeteaseQRRealClientReachesSuccess(t *testing.T) {
	const musicU = "MUSICUVALUE_0123456789abcdef"
	h := newNeteaseQRHarness(t,
		`{"code":801,"message":"等待扫码"}`,
		`{"code":802,"message":"授权中","nickname":"rio"}`,
		`{"code":803,"message":"授权登陆成功","cookie":"MUSIC_U=`+musicU+`; Max-Age=1296000; Path=/;__csrf=csrfvalue123; Path=/"}`)
	admin := h.login(testAdminPassword)
	if accountLoggedIn(t, h, admin, "netease") {
		t.Fatal("netease logged in before QR login")
	}
	start := h.qrStart(admin, "netease")
	h.waitQRState(admin, "netease", start.SessionID, qrStateSuccess)

	body := expectStatus(t, h.do("GET", "/api/admin/accounts/netease/qr/"+start.SessionID, nil, nil, admin), http.StatusOK, "")
	if strings.Contains(body, musicU) || strings.Contains(body, "csrfvalue123") {
		t.Fatalf("status response leaks cookie: %s", body)
	}
	if !strings.Contains(body, `"account":`) || !strings.Contains(body, `"logged_in":true`) {
		t.Fatalf("success response lacks refreshed account: %s", body)
	}
	if !accountLoggedIn(t, h, admin, "netease") {
		t.Fatal("accounts list not refreshed after QR success")
	}
}

func TestNeteaseQRRiskControlFailsInsteadOfWaiting(t *testing.T) {
	h := newNeteaseQRHarness(t, `{"code":-462,"data":{"verifyType":40,"blockText":"验证成功后，可进行下一步操作哦~"}}`)
	admin := h.login(testAdminPassword)
	start := h.qrStart(admin, "netease")
	msg := h.waitQRState(admin, "netease", start.SessionID, qrStateFailed)
	if !strings.Contains(msg, "-462") || !strings.Contains(msg, "风控") {
		t.Fatalf("failed message = %q", msg)
	}
}
