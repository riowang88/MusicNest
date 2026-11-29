package soda

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

type sodaRewrite struct{ target *url.URL }

func (rt sodaRewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.URL.Scheme, r2.URL.Host = rt.target.Scheme, rt.target.Host
	return http.DefaultTransport.RoundTrip(r2)
}

// Bodies copied from www.douyin.com's real answers to a session cookie that
// is not a douyin.com login (2026-11-29).
func TestSodaStatusSurfacesDouyinReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/aweme/v1/web/user/profile/self/":
			_, _ = w.Write([]byte(`{"extra":null,"status_code":8,"status_msg":"用户未登录","user":null}`))
		case "/passport/web/account/info/":
			_, _ = w.Write([]byte(`{"data":{"captcha":"","desc_url":"","description":"会话过期，请重新登录","error_code":1},"message":"error"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	c := NewClient("sessionid=PARTNERSESSION0123456789; sid_tt=PARTNERSESSION0123456789", 5*time.Second, nil)
	c.httpClient = &http.Client{Transport: sodaRewrite{u}, Timeout: 5 * time.Second}

	_, err := c.FetchSelfProfile(context.Background())
	var nl *sodaNotLoggedInError
	if !errors.As(err, &nl) || !strings.Contains(nl.Reason, "用户未登录") || !strings.Contains(nl.Reason, "会话过期") {
		t.Fatalf("err = %v", err)
	}
	st, err := NewPlatform(c).AccountStatus(context.Background())
	if err != nil || st.LoggedIn {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if !strings.Contains(st.Summary, "抖音返回: 用户未登录") || !strings.Contains(st.Summary, "music.douyin.com") {
		t.Fatalf("summary lacks the douyin reason: %q", st.Summary)
	}
	if strings.Contains(st.Summary, "PARTNERSESSION") {
		t.Fatal("summary leaks cookie value")
	}
}

// Live reproduction against www.douyin.com (manual: SODA_LIVE=1).
func TestSodaLiveNonDouyinSession(t *testing.T) {
	if os.Getenv("SODA_LIVE") == "" {
		t.Skip("set SODA_LIVE=1")
	}
	c := NewClient("sessionid=0123456789abcdef0123456789abcdef; sid_tt=0123456789abcdef0123456789abcdef", 15*time.Second, nil)
	st, _ := NewPlatform(c).AccountStatus(context.Background())
	t.Logf("live summary:\n%s", st.Summary)
}
