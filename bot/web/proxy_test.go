package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/liuran001/MusicBot-Go/bot/config"
	"github.com/liuran001/MusicBot-Go/bot/httpproxy"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

type applyingPlatform struct {
	*fakePlatform
	mu      sync.Mutex
	applied []httpproxy.Config
}

func (a *applyingPlatform) ApplyAPIProxy(cfg httpproxy.Config) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applied = append(a.applied, cfg)
	return nil
}

func (a *applyingPlatform) last() httpproxy.Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.applied) == 0 {
		return httpproxy.Config{}
	}
	return a.applied[len(a.applied)-1]
}

func TestPlatformProxyPersistMaskAndApply(t *testing.T) {
	h := newHarness(t)
	ytm := &applyingPlatform{fakePlatform: &fakePlatform{name: "youtubemusic"}}
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(ytm)
	h.cfg.mu.Lock()
	h.cfg.plugins["youtubemusic"] = config.PluginConfig{}
	h.cfg.mu.Unlock()
	admin := h.login(testAdminPassword)
	hdr := map[string]string{csrfHeader: admin.csrf}
	path := "/api/admin/accounts/youtubemusic/proxy"

	// Authz: listener key and missing CSRF.
	expectStatus(t, h.do("PUT", path, map[string]string{"mode": "direct"}, map[string]string{"X-API-Key": testAPIKey}, nil), http.StatusForbidden, "forbidden")
	expectStatus(t, h.do("PUT", path, map[string]string{"mode": "direct"}, nil, admin), http.StatusForbidden, "csrf_failed")

	// Custom proxy with credentials: persisted, applied, never returned.
	body := expectStatus(t, h.do("PUT", path, map[string]string{"mode": "custom", "url": "http://user:S3CRETPASS@192.168.31.18:7777", "download_mode": "api"}, hdr, admin), http.StatusOK, "")
	if strings.Contains(body, "S3CRETPASS") || strings.Contains(body, "user:") {
		t.Fatalf("response leaks proxy auth: %s", body)
	}
	var resp struct {
		Proxy   platformProxyDTO `json:"proxy"`
		Applied bool             `json:"applied"`
	}
	_ = json.Unmarshal([]byte(body), &resp)
	if !resp.Applied || resp.Proxy.Mode != "custom" || resp.Proxy.Custom.URL != "http://192.168.31.18:7777" || !resp.Proxy.Custom.AuthSet || resp.Proxy.EffectiveAPI != "http://192.168.31.18:7777" || resp.Proxy.DownloadMode != "api" {
		t.Fatalf("proxy view = %+v", resp)
	}
	if got := ytm.last(); got.Host != "192.168.31.18" || got.Port != 7777 || got.Auth != "user:S3CRETPASS" {
		t.Fatalf("runtime apply got %+v", got)
	}
	if v, _ := h.cfg.pluginStr("youtubemusic", "api_proxy_auth"); v != "user:S3CRETPASS" {
		t.Fatalf("auth not persisted: %q", v)
	}
	// Re-save without credentials (the browser never has them): auth kept.
	expectStatus(t, h.do("PUT", path, map[string]string{"mode": "custom", "url": "http://192.168.31.18:7777"}, hdr, admin), http.StatusOK, "")
	if v, _ := h.cfg.pluginStr("youtubemusic", "api_proxy_auth"); v != "user:S3CRETPASS" {
		t.Fatalf("auth dropped on re-save: %q", v)
	}
	// Different host: old credentials are not carried over.
	expectStatus(t, h.do("PUT", path, map[string]string{"mode": "custom", "url": "socks5://10.0.0.2:1080"}, hdr, admin), http.StatusOK, "")
	if v, _ := h.cfg.pluginStr("youtubemusic", "api_proxy_auth"); v != "" {
		t.Fatalf("auth leaked to another proxy: %q", v)
	}
	// Direct: applied as "no proxy".
	expectStatus(t, h.do("PUT", path, map[string]string{"mode": "direct", "download_mode": "direct"}, hdr, admin), http.StatusOK, "")
	if ytm.last().EnabledAndReady() {
		t.Fatalf("direct not applied: %+v", ytm.last())
	}
	// Bad input.
	expectStatus(t, h.do("PUT", path, map[string]string{"mode": "custom", "url": "ftp://x:1"}, hdr, admin), http.StatusBadRequest, "bad_request")
	expectStatus(t, h.do("PUT", path, map[string]string{"mode": "weird"}, hdr, admin), http.StatusBadRequest, "bad_request")
	// Platforms without runtime apply say so.
	body = expectStatus(t, h.do("PUT", "/api/admin/accounts/fakedirect/proxy", map[string]string{"mode": "direct"}, hdr, admin), http.StatusOK, "")
	if !strings.Contains(body, `"restart_required":true`) {
		t.Fatalf("restart flag missing: %s", body)
	}
	// Audit carries routes only.
	audit := expectStatus(t, h.do("GET", "/api/admin/audit", nil, nil, admin), http.StatusOK, "")
	if !strings.Contains(audit, "account.proxy_update") || strings.Contains(audit, "S3CRETPASS") {
		t.Fatalf("audit: %s", audit)
	}
}

func TestGlobalProxyPersistAndMask(t *testing.T) {
	h := newHarness(t)
	ytm := &applyingPlatform{fakePlatform: &fakePlatform{name: "youtubemusic"}}
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(ytm)
	admin := h.login(testAdminPassword)
	hdr := map[string]string{csrfHeader: admin.csrf}
	api, dl := "http://u:GLOBALPASS@proxy.lan:8080", "socks5://d:DLPASS@proxy.lan:1080"
	body := expectStatus(t, h.do("PUT", "/api/admin/proxy", map[string]*string{"api_url": &api, "download_url": &dl}, hdr, admin), http.StatusOK, "")
	if strings.Contains(body, "GLOBALPASS") || strings.Contains(body, "DLPASS") || !strings.Contains(body, `"url":"http://proxy.lan:8080"`) || !strings.Contains(body, `"url":"socks5://proxy.lan:1080"`) {
		t.Fatalf("global response: %s", body)
	}
	if h.cfg.GetString("ApiProxyAuth") != "u:GLOBALPASS" || h.cfg.GetString("DownloadProxy") != "socks5://d:DLPASS@proxy.lan:1080" {
		t.Fatalf("not persisted: %q %q", h.cfg.GetString("ApiProxyAuth"), h.cfg.GetString("DownloadProxy"))
	}
	// Platforms following the global proxy get it applied.
	if got := ytm.last(); got.Host != "proxy.lan" {
		t.Fatalf("global not applied to following platform: %+v", got)
	}
	h.envLock["DownloadProxy"] = true
	empty := ""
	expectStatus(t, h.do("PUT", "/api/admin/proxy", map[string]*string{"download_url": &empty}, hdr, admin), http.StatusConflict, "env_locked")
}

func TestProxyConnectionTest(t *testing.T) {
	h := newHarness(t)
	egress := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ip":"203.0.113.77","country":"SG","region":"Singapore","org":"AS63949 Akamai"}`))
	}))
	defer egress.Close()
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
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
	h.srv.egressURL = egress.URL
	admin := h.login(testAdminPassword)
	hdr := map[string]string{csrfHeader: admin.csrf}
	expectStatus(t, h.do("PUT", "/api/admin/accounts/fakedirect/proxy", map[string]string{"mode": "custom", "url": proxy.URL}, hdr, admin), http.StatusOK, "")

	body := expectStatus(t, h.do("POST", "/api/admin/accounts/fakedirect/proxy/test", nil, hdr, admin), http.StatusOK, "")
	var out struct {
		Route  string       `json:"route"`
		Egress egressResult `json:"egress"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	if hits.Load() == 0 || out.Route != strings.Replace(proxy.URL, "http://", "http://", 1) || out.Egress.Status != 200 || out.Egress.Country != "SG" || out.Egress.IP != "203.0.113.*" {
		t.Fatalf("test result: hits=%d %s", hits.Load(), body)
	}
	expectStatus(t, h.do("POST", "/api/admin/accounts/fakedirect/proxy/test", nil, nil, admin), http.StatusForbidden, "csrf_failed")
}
