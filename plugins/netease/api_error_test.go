package netease

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func TestNormalizeMusicU(t *testing.T) {
	cases := map[string]string{
		"":                       "",
		"   ":                    "",
		"YOUR_MUSIC_U_COOKIE":    "",
		" your_music_u_cookie ":  "",
		"`YOUR_MUSIC_U_COOKIE`":  "",
		"\"\"":                   "",
		"<MUSIC_U>":              "",
		"00ABCDEF0123456789":     "00ABCDEF0123456789",
		" `00ABCDEF0123456789` ": "00ABCDEF0123456789",
	}
	for in, want := range cases {
		if got := normalizeMusicU(in); got != want {
			t.Errorf("normalizeMusicU(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewTreatsPlaceholderCookieAsAnonymous(t *testing.T) {
	for _, v := range []string{"YOUR_MUSIC_U_COOKIE", "  ", ""} {
		c := New(v, false, nil)
		if len(c.baseData.Cookies) != 0 {
			t.Fatalf("New(%q) set cookies %v, want none", v, c.baseData.Cookies)
		}
		if _, ok := c.CookieMap()["MUSIC_U"]; ok {
			t.Fatalf("New(%q) exposes MUSIC_U", v)
		}
	}
	c := New("realvalue", false, nil)
	if got := c.CookieMap()["MUSIC_U"]; got != "realvalue" {
		t.Fatalf("real cookie dropped: %q", got)
	}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// serveFixture returns an eapi-shaped option pointed at a local server that
// replies with the recorded body, plus a hit counter.
func serveFixture(t *testing.T, body string) (EAPIOption, RequestData, *int32) {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	opt := EAPIOption{Path: songURLAPI, Url: srv.URL, Json: `{}`}
	return opt, RequestData{Client: srv.Client()}, &hits
}

func TestRiskControlObjectIsTypedErrorNotUnmarshalFailure(t *testing.T) {
	opt, data, _ := serveFixture(t, fixture(t, "risk_control_462.json"))

	_, err := doJSONRequest[SongsURLData](context.Background(), data, opt)
	if err == nil {
		t.Fatal("expected error for -462 body")
	}
	if strings.Contains(err.Error(), "cannot unmarshal") {
		t.Fatalf("got raw unmarshal error: %v", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != -462 || apiErr.VerifyType != 40 {
		t.Fatalf("want APIError{-462, verifyType 40}, got %#v", err)
	}
	if !errors.Is(err, platform.ErrRateLimited) {
		t.Fatalf("-462 should unwrap to ErrRateLimited: %v", err)
	}

	// Song detail used to decode the same body "successfully" into zero songs,
	// which surfaced as a misleading "resource not found".
	_, err = doJSONRequest[SongsDetailData](context.Background(), data, opt)
	if !errors.Is(err, platform.ErrRateLimited) {
		t.Fatalf("detail: want ErrRateLimited, got %v", err)
	}
}

func TestNeedLoginMapsToAuthRequired(t *testing.T) {
	opt, data, _ := serveFixture(t, fixture(t, "need_login_301.json"))
	_, err := doJSONRequest[SongsURLData](context.Background(), data, opt)
	if !errors.Is(err, platform.ErrAuthRequired) {
		t.Fatalf("want ErrAuthRequired, got %v", err)
	}
	if !strings.Contains(err.Error(), "login required") {
		t.Fatalf("unclear message: %v", err)
	}
}

func TestSuccessFixturesStillDecode(t *testing.T) {
	opt, data, _ := serveFixture(t, fixture(t, "song_url_ok.json"))
	urls, err := doJSONRequest[SongsURLData](context.Background(), data, opt)
	if err != nil || len(urls.Data) != 1 || urls.Data[0].Url == "" || urls.Data[0].Br != 128000 {
		t.Fatalf("song url decode: %+v err=%v", urls, err)
	}

	opt, data, _ = serveFixture(t, fixture(t, "song_detail_ok.json"))
	detail, err := doJSONRequest[SongsDetailData](context.Background(), data, opt)
	if err != nil || len(detail.Songs) != 1 || detail.Songs[0].Name != "晴天" {
		t.Fatalf("detail decode: %+v err=%v", detail, err)
	}
}

func TestParseAPIErrorIgnoresSuccessAndNonEnvelope(t *testing.T) {
	for _, body := range []string{`{"code":200,"data":[]}`, `{"songs":[]}`, `[1,2]`, `not json`, `{"code":0}`} {
		if e := parseAPIError(body); e != nil {
			t.Errorf("parseAPIError(%q) = %v, want nil", body, e)
		}
	}
	if e := parseAPIError(`{"code":-460,"message":"Cheating"}`); e == nil || !errors.Is(e, platform.ErrRateLimited) {
		t.Errorf("-460 not classified: %v", e)
	}
	if e := parseAPIError(`{"code":400,"message":"bad"}`); e == nil || e.Unwrap() != nil || !strings.Contains(e.Error(), "bad") {
		t.Errorf("generic code: %v", e)
	}
}

func TestWithRetryDoesNotRetryRiskControl(t *testing.T) {
	client := New("", false, nil)
	client.maxRetries = 3
	client.minBackoff = time.Millisecond
	client.maxBackoff = time.Millisecond

	attempts := 0
	err := client.withRetry(context.Background(), func() error {
		attempts++
		return &APIError{Code: neteaseCodeRiskControl}
	})
	if attempts != 1 {
		t.Fatalf("risk-control error retried %d times", attempts)
	}
	if !errors.Is(err, platform.ErrRateLimited) {
		t.Fatalf("unexpected err %v", err)
	}
}
