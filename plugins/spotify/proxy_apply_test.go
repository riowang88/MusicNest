package spotify

import (
	"net/http"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/httpproxy"
)

type httpCapture struct {
	settingSource
	hc *http.Client
}

func (h *httpCapture) SetHTTPClient(hc *http.Client) { h.hc = hc }

func proxyOf(t *testing.T, hc *http.Client) string {
	t.Helper()
	tr, ok := hc.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		return ""
	}
	req, _ := http.NewRequest("GET", "https://api.spotify.com/", nil)
	u, _ := tr.Proxy(req)
	if u == nil {
		return ""
	}
	return u.String()
}

func TestSpotifyApplyAPIProxyUpdatesBothPaths(t *testing.T) {
	src := &httpCapture{}
	p := NewPlatform(NewClient("", "", "", time.Second, nil)).WithNativeSource(src)
	cfg, _ := httpproxy.ParseProxyURL("socks5://192.168.31.18:7777")
	if err := p.ApplyAPIProxy(cfg); err != nil {
		t.Fatal(err)
	}
	if got := proxyOf(t, p.client.http()); got != "socks5://192.168.31.18:7777" {
		t.Fatalf("web api client proxy = %q", got)
	}
	if src.hc == nil || proxyOf(t, src.hc) != "socks5://192.168.31.18:7777" {
		t.Fatal("native audio client not switched")
	}
	if err := p.ApplyAPIProxy(httpproxy.Config{}); err != nil {
		t.Fatal(err)
	}
	if got := proxyOf(t, src.hc); got != "" {
		t.Fatalf("native client still proxied: %q", got)
	}
}
