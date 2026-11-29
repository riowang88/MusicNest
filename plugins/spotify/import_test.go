package spotify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/plugins/spotify/native"
)

type settingSource struct {
	fakeSpotifyProbeSource
	got string
}

func (s *settingSource) SetCookie(v string) { s.got = v; s.cookie = v != "" }

func TestSpotifyImportCookieAppliesAndPersists(t *testing.T) {
	src := &settingSource{fakeSpotifyProbeSource: fakeSpotifyProbeSource{device: true, product: "premium"}}
	var saved map[string]string
	p := NewPlatform(NewClient("", "", "", time.Second, nil)).WithNativeSource(src).WithPersist(func(m map[string]string) error { saved = m; return nil })

	res, err := p.ImportCookie(context.Background(), " sp_dc=AQSPDCVALUE_0123456789 ")
	if err != nil || !res.Updated {
		t.Fatalf("import: %+v %v", res, err)
	}
	if src.got != "AQSPDCVALUE_0123456789" || saved["sp_dc"] != "AQSPDCVALUE_0123456789" {
		t.Fatalf("applied %q, saved %v", src.got, saved)
	}
	if !strings.Contains(res.Message, "premium") || strings.Contains(res.Message, "AQSPDC") {
		t.Fatalf("message = %q", res.Message)
	}
	if _, err := p.ImportCookie(context.Background(), "a b; c"); err == nil {
		t.Fatal("garbage accepted")
	}
}

// The real Widevine client drops tokens minted from the old cookie and uses
// the new one on the next token fetch.
func TestWidevineClientSetCookieResetsTokens(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Cookie"))
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := native.NewWidevineClient(native.WidevineOptions{Cookie: "", HTTPClient: &http.Client{Transport: rewriteToServer(srv.URL)}})
	if c.Configured() {
		t.Fatal("configured without cookie")
	}
	c.SetCookie(" NEWSPDC ")
	if !c.Configured() {
		t.Fatal("SetCookie not applied")
	}
	_, _ = c.AccountProduct(context.Background())
	if len(seen) == 0 || !strings.Contains(seen[0], "sp_dc=NEWSPDC") {
		t.Fatalf("token fetch did not use the new cookie: %v", seen)
	}
}

type rewriteRT struct{ base string }

func (r rewriteRT) RoundTrip(req *http.Request) (*http.Response, error) {
	r2 := req.Clone(req.Context())
	u := r.base
	r2.URL.Scheme, r2.URL.Host = "http", strings.TrimPrefix(u, "http://")
	return http.DefaultTransport.RoundTrip(r2)
}

func rewriteToServer(base string) http.RoundTripper { return rewriteRT{base} }
