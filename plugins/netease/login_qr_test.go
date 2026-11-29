package netease

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

type rewriteTransport struct{ target *url.URL }

func (rt rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.URL.Scheme, r2.URL.Host = rt.target.Scheme, rt.target.Host
	return http.DefaultTransport.RoundTrip(r2)
}

// fakeNeteaseQR serves unikey and then the given check bodies in order (the
// last one repeats). Paths match the real weapi endpoints.
func fakeNeteaseQR(t *testing.T, checks ...string) *Client {
	t.Helper()
	var mu sync.Mutex
	i := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/weapi/login/qrcode/unikey"):
			_, _ = w.Write([]byte(`{"code":200,"unikey":"KEY123"}`))
		case strings.HasSuffix(r.URL.Path, "/weapi/login/qrcode/client/login"):
			mu.Lock()
			body := checks[min(i, len(checks)-1)]
			i++
			mu.Unlock()
			if strings.Contains(body, `"code":803`) {
				http.SetCookie(w, &http.Cookie{Name: "MUSIC_A_T", Value: "1500000000000"})
			}
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	c := New("", false, nil)
	c.baseData.Client = &http.Client{Transport: rewriteTransport{u}}
	return c
}

func collectQR(t *testing.T, c *Client) ([]platform.QRLoginUpdate, []error) {
	t.Helper()
	p := NewPlatform(c, false)
	s, err := p.StartQRLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.Image.URL, "codekey=KEY123") || len(s.Image.PNG) == 0 {
		t.Fatalf("bad image: %+v", s.Image.URL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var ups []platform.QRLoginUpdate
	var errs []error
	s.Poll(ctx, func(u platform.QRLoginUpdate, err error) {
		if err != nil {
			errs = append(errs, err)
			return
		}
		ups = append(ups, u)
	})
	return ups, errs
}

func TestQRLoginScannedThenSuccessStoresCookie(t *testing.T) {
	c := fakeNeteaseQR(t,
		`{"code":801,"message":"等待扫码"}`,
		`{"code":802,"message":"授权中","nickname":"rio"}`,
		`{"code":803,"message":"授权登陆成功","cookie":"MUSIC_U=abcdefabcdef123456; Max-Age=1296000; Expires=Sat, 14 Dec 2026 08:00:00 GMT; Path=/;__csrf=xyz123456; Path=/"}`)
	ups, errs := collectQR(t, c)
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	var states []string
	for _, u := range ups {
		states = append(states, u.State)
	}
	if strings.Join(states, ",") != "scanned,success" {
		t.Fatalf("states = %v", states)
	}
	if ups[1].Status == nil || !ups[1].Status.LoggedIn {
		t.Fatalf("success without logged-in status: %+v", ups[1].Status)
	}
	cookies := c.CookieMap()
	if cookies["MUSIC_U"] != "abcdefabcdef123456" || cookies["__csrf"] != "xyz123456" || cookies["MUSIC_A_T"] == "" {
		t.Fatalf("cookies not imported: %v", keysOf(cookies))
	}
	for _, attr := range []string{"Path", "Max-Age", "Expires"} {
		if _, ok := cookies[attr]; ok {
			t.Fatalf("cookie attribute %q stored as a cookie: %v", attr, keysOf(cookies))
		}
	}
}

// Regression: the check endpoint answers -462 from risk-controlled egress IPs.
// It used to be mapped to "pending" and deduped, so the page sat on 等待扫码.
func TestQRLoginRiskControlIsAnError(t *testing.T) {
	c := fakeNeteaseQR(t, `{"code":-462,"data":{"verifyType":40,"blockText":"验证成功后，可进行下一步操作哦~"}}`)
	ups, errs := collectQR(t, c)
	if len(ups) != 0 || len(errs) != 1 || !errors.Is(errs[0], platform.ErrRateLimited) {
		t.Fatalf("ups=%+v errs=%v", ups, errs)
	}
}

func TestQRLoginUnknownCodeSurfaces(t *testing.T) {
	c := fakeNeteaseQR(t, `{"code":801}`, `{"code":8821,"message":"需要行为验证码验证"}`, `{"code":8821,"message":"需要行为验证码验证"}`, `{"code":800}`)
	ups, _ := collectQR(t, c)
	if len(ups) != 2 || !strings.Contains(ups[0].Message, "需要行为验证码验证") || ups[1].State != "expired" {
		t.Fatalf("ups = %+v", ups)
	}
}

func TestCreateQRCodeKeyRiskControlTyped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":-462,"data":{"verifyType":40}}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	c := New("", false, nil)
	c.baseData.Client = &http.Client{Transport: rewriteTransport{u}}
	_, err := c.CreateQRCodeKey(context.Background())
	if !errors.Is(err, platform.ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
