package download

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func TestDownloadProxyFuncSelection(t *testing.T) {
	global, _ := url.Parse("http://global.example:1")
	resolve := func(p string) string {
		switch p {
		case "":
			return "http://global.example:1"
		case "youtubemusic":
			return "socks5://127.0.0.1:7777"
		case "netease":
			return "" // direct
		}
		return "http://global.example:1"
	}
	fn := downloadProxyFunc(global, resolve)
	req := func(ctx context.Context) *http.Request {
		r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://cdn.example/a.mp3", nil)
		return r
	}
	cases := []struct {
		ctx  context.Context
		want string
	}{
		{context.Background(), "http://global.example:1"},
		{WithPlatform(context.Background(), "youtubemusic"), "socks5://127.0.0.1:7777"},
		{WithPlatform(context.Background(), "netease"), ""},
		{WithPlatform(context.Background(), "kuwo"), "http://global.example:1"},
	}
	for _, c := range cases {
		u, err := fn(req(c.ctx))
		got := ""
		if u != nil {
			got = u.String()
		}
		if err != nil || got != c.want {
			t.Errorf("proxy = %q (%v), want %q", got, err, c.want)
		}
	}
	// No resolver: always the global proxy (legacy behaviour).
	if u, _ := downloadProxyFunc(global, nil)(req(WithPlatform(context.Background(), "netease"))); u == nil || u.String() != global.String() {
		t.Errorf("nil resolver = %v", u)
	}
}

// End to end: the media request of a tagged download goes through the
// platform's proxy; an untagged one does not.
func TestDownloadUsesPlatformProxy(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("AUDIOBYTES"))
	}))
	defer origin.Close()
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1) // plain-HTTP forward proxy: absolute URL in the request line
		resp, err := http.Get(r.URL.String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer proxy.Close()

	svc := NewDownloadService(DownloadServiceOptions{
		Timeout:          10 * time.Second,
		ProxyForPlatform: func(p string) string { return map[string]string{"viaproxy": proxy.URL}[p] },
	})
	dir := t.TempDir()
	if _, err := svc.Download(WithPlatform(context.Background(), "viaproxy"), &platform.DownloadInfo{URL: origin.URL + "/a.mp3"}, filepath.Join(dir, "a.mp3"), nil); err != nil {
		t.Fatal(err)
	}
	if proxied.Load() == 0 {
		t.Fatal("tagged download bypassed the platform proxy")
	}
	before := proxied.Load()
	if _, err := svc.Download(WithPlatform(context.Background(), "direct"), &platform.DownloadInfo{URL: origin.URL + "/b.mp3"}, filepath.Join(dir, "b.mp3"), nil); err != nil {
		t.Fatal(err)
	}
	if proxied.Load() != before {
		t.Fatal("direct platform went through the proxy")
	}
}
