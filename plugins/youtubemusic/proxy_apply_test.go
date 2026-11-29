package youtubemusic

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/httpproxy"
)

// A fake forward proxy that records CONNECT targets and refuses them.
func connectRecorder(t *testing.T) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.Host)
		mu.Unlock()
		http.Error(w, "no", http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string{}, seen...) }
}

func TestApplyAPIProxyAtRuntime(t *testing.T) {
	proxy, seen := connectRecorder(t)
	cfg, err := httpproxy.ParseProxyURL(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	p := NewPlatform(NewClient("", 3*time.Second, nil))
	if err := p.ApplyAPIProxy(cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = p.client.Search(ctx, "x", 1)
	if err == nil || len(seen()) == 0 || !strings.Contains(seen()[0], "CONNECT music.youtube.com:443") {
		t.Fatalf("search did not go through the new proxy: err=%v seen=%v", err, seen())
	}
	// Back to no proxy: the recorder sees nothing more.
	if err := p.ApplyAPIProxy(httpproxy.Config{}); err != nil {
		t.Fatal(err)
	}
	before := len(seen())
	tr, _ := p.client.client().Transport.(*http.Transport)
	if tr != nil && tr.Proxy != nil {
		req, _ := http.NewRequest("GET", "https://music.youtube.com/", nil)
		if u, _ := tr.Proxy(req); u != nil && strings.Contains(u.Host, strings.TrimPrefix(proxy.URL, "http://")) {
			t.Fatal("old proxy still configured")
		}
	}
	if len(seen()) != before {
		t.Fatal("proxy hit after switching to direct")
	}
}

// A hang is reported with the phase it was stuck in.
func TestCallErrorNamesPhase(t *testing.T) {
	c := NewClient("", 5*time.Second, nil)
	c.httpClient = &http.Client{Transport: httpproxy.NewBaseTransport(5 * time.Second)} // ignore env proxies
	// 10.255.255.1 is non-routable: TCP connect hangs until the ctx ends.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://10.255.255.1/", nil)
	_, err := c.do(req, "probe")
	if err == nil || !strings.Contains(err.Error(), "卡在 TCP 连接") {
		t.Fatalf("err = %v", err)
	}
}
