package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	webui "github.com/liuran001/MusicBot-Go/web"
)

func testStaticFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte(`<html><script src="/assets/__V__/js/main.js"></script></html>`)},
		"sw.js":                {Data: []byte(`const VERSION = '__V__';`)},
		"manifest.webmanifest": {Data: []byte(`{"icons":[{"src":"/assets/__V__/icon.svg"}]}`)},
		"assets/js/main.js":    {Data: []byte(`import './api.js';`)},
		"assets/app.css":       {Data: []byte(`body{}`)},
	}
}

func doGet(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStaticSPAFallbackAndCacheHeaders(t *testing.T) {
	h := NewStaticHandler(testStaticFS(), "v123")

	for _, p := range []string{"/", "/library", "/playlists/7", "/admin/accounts", "/login"} {
		rec := doGet(t, h, http.MethodGet, p)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", p, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("%s: Cache-Control %q, want no-cache", p, got)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("%s: Content-Type %q", p, ct)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "/assets/v123/js/main.js") || strings.Contains(body, "__V__") {
			t.Fatalf("%s: version not substituted: %s", p, body)
		}
	}

	rec := doGet(t, h, http.MethodGet, "/assets/v123/js/main.js")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != cacheImmutable {
		t.Fatalf("asset: status %d cache %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Fatalf("asset content type %q", ct)
	}
	if rec := doGet(t, h, http.MethodGet, "/assets/v123/app.css"); !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("css content type %q", rec.Header().Get("Content-Type"))
	}

	// Stale or unknown versions, missing files and traversal are 404, never HTML.
	for _, p := range []string{"/assets/old/js/main.js", "/assets/v123/nope.js", "/assets/v123/../index.html", "/assets/v123", "/favicon.ico", "/robots.txt"} {
		rec := doGet(t, h, http.MethodGet, p)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status %d, want 404", p, rec.Code)
		}
	}

	sw := doGet(t, h, http.MethodGet, "/sw.js")
	if sw.Code != http.StatusOK || sw.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(sw.Body.String(), "'v123'") {
		t.Fatalf("sw.js: %d %q %s", sw.Code, sw.Header().Get("Cache-Control"), sw.Body.String())
	}
	if ct := sw.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Fatalf("sw.js content type %q", ct)
	}
	mf := doGet(t, h, http.MethodGet, "/manifest.webmanifest")
	if mf.Code != http.StatusOK || !strings.Contains(mf.Body.String(), "/assets/v123/icon.svg") {
		t.Fatalf("manifest: %d %s", mf.Code, mf.Body.String())
	}

	if rec := doGet(t, h, http.MethodHead, "/library"); rec.Code != http.StatusOK {
		t.Fatalf("HEAD fallback: %d", rec.Code)
	}
	if rec := doGet(t, h, http.MethodPost, "/library"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d, want 405", rec.Code)
	}
}

func TestStaticDoesNotSwallowAPI(t *testing.T) {
	// Directly: the handler itself refuses /api paths.
	h := NewStaticHandler(testStaticFS(), "v1")
	for _, p := range []string{"/api", "/api/", "/api/nope", "/api/library/tracks"} {
		rec := doGet(t, h, http.MethodGet, p)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"not_found"`) {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body.String())
		}
	}

	// Through the real router with the embedded frontend mounted by default.
	srv := New(Options{})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	res, err := http.Get(ts.URL + "/api/does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "no such endpoint") {
		t.Fatalf("unknown /api path: %d %s", res.StatusCode, body)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("unknown /api path content type %q", ct)
	}

	res, err = http.Get(ts.URL + "/api/health")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("health: %d %s", res.StatusCode, body)
	}

	// The embedded index is served for client routes, with the real version.
	res, err = http.Get(ts.URL + "/downloads")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), "/assets/"+webui.Version()+"/js/main.js") {
		t.Fatalf("embedded index: %d %.200s", res.StatusCode, body)
	}
	if res.Header.Get("Cache-Control") != "no-cache" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("embedded index headers: %v", res.Header)
	}

	// Every embedded asset referenced by the service worker shell exists.
	sw := doGet(t, srv.Handler(), http.MethodGet, "/sw.js").Body.String()
	for _, line := range strings.Split(sw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ASSET_PREFIX + '") {
			continue
		}
		rel := strings.TrimSuffix(strings.TrimPrefix(line, "ASSET_PREFIX + '"), "',")
		p := "/assets/" + webui.Version() + "/" + rel
		if rec := doGet(t, srv.Handler(), http.MethodGet, p); rec.Code != http.StatusOK {
			t.Fatalf("sw shell asset %s: %d", p, rec.Code)
		}
	}
}
