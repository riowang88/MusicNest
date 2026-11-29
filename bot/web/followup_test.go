package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func TestPlayResolveReportsModeWithoutFetchingAudio(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	row, err := lib.addTrack("fakedirect", "1", "Local")
	if err != nil {
		t.Fatal(err)
	}
	type resolved struct {
		Mode           string `json:"mode"`
		URL            string `json:"url"`
		ProxyURL       string `json:"proxy_url"`
		LibraryTrackID uint   `json:"library_track_id"`
		Format         string `json:"format"`
	}
	get := func(path string) resolved {
		t.Helper()
		resp := h.do("GET", path, nil, nil, nil)
		body := expectStatus(t, resp, http.StatusOK, "")
		if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
			t.Fatalf("%s: content type %q", path, resp.Header.Get("Content-Type"))
		}
		var v resolved
		decodeInto(t, body, &v)
		return v
	}

	v := get("/api/play/fakedirect/1?resolve=1&key=" + testAPIKey)
	if v.Mode != "local" || v.LibraryTrackID != row.ID || v.URL != fmt.Sprintf("/api/library/tracks/%d/stream?key=%s", row.ID, testAPIKey) {
		t.Fatalf("local: %+v", v)
	}
	v = get("/api/play/fakedirect/2?resolve=1&key=" + testAPIKey)
	if v.Mode != "direct" || v.URL != h.upstream.URL+"/direct.mp3" || !strings.HasPrefix(v.ProxyURL, "/api/play/fakedirect/2?") || !strings.Contains(v.ProxyURL, "proxy=1") || !strings.Contains(v.ProxyURL, "key="+testAPIKey) {
		t.Fatalf("direct: %+v", v)
	}
	v = get("/api/play/fakereferer/3?resolve=1&key=" + testAPIKey)
	if v.Mode != "proxy" || v.URL != v.ProxyURL || v.Format != "mp3" {
		t.Fatalf("proxy: %+v", v)
	}
	// The proxy URL actually plays.
	resp := h.do("GET", v.URL, nil, map[string]string{"Range": "bytes=0-3"}, nil)
	body := expectStatus(t, resp, http.StatusPartialContent, "")
	if body != string(h.content[:4]) {
		t.Fatalf("proxy url body %q", body)
	}
	h.rangesMu.Lock()
	n := len(h.ranges)
	h.rangesMu.Unlock()
	if n != 1 { // only the explicit proxy fetch above reached the CDN
		t.Fatalf("upstream requests = %d, want 1 (resolve must not fetch audio)", n)
	}
	resp = h.do("GET", "/api/play/applemusic/9?resolve=1&key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusConflict, "drm_download_required")
}

func TestLibraryArtistsAndAlbums(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	ctx := context.Background()
	add := func(trackID, title, artist, albumArtist, album string, year int, cover bool) {
		row := &db.LibraryTrackModel{Platform: "fakedirect", TrackID: trackID, Title: title, Artist: artist, AlbumArtist: albumArtist,
			Album: album, Year: year, DurationSec: 100, Format: "mp3", RelPath: "x/" + trackID + ".mp3"}
		if cover {
			row.CoverRelPath = "x/cover.jpg"
		}
		if err := h.store.SaveLibraryTrack(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	add("1", "A1", "陈奕迅", "陈奕迅", "U87", 2005, false)
	add("2", "A2", "陈奕迅", "陈奕迅", "U87", 2005, true)
	add("3", "B1", "陈奕迅, 王菲", "陈奕迅", "Duets", 0, false)
	add("4", "C1", "林俊杰", "", "江南", 2004, true) // no album artist: falls back to artist
	_ = lib
	key := map[string]string{apiKeyHeader: testAPIKey}

	resp := h.do("GET", "/api/library/artists", nil, key, nil)
	body := expectStatus(t, resp, http.StatusOK, "")
	var artists struct {
		Artists []struct {
			Name         string `json:"name"`
			TrackCount   int    `json:"track_count"`
			AlbumCount   int    `json:"album_count"`
			CoverTrackID *uint  `json:"cover_track_id"`
			CoverURL     string `json:"cover_url"`
		} `json:"artists"`
		Total int `json:"total"`
	}
	decodeInto(t, body, &artists)
	if artists.Total != 2 || len(artists.Artists) != 2 {
		t.Fatalf("artists: %s", body)
	}
	byName := map[string]int{}
	for i, a := range artists.Artists {
		byName[a.Name] = i
	}
	eason := artists.Artists[byName["陈奕迅"]]
	if eason.TrackCount != 3 || eason.AlbumCount != 2 || eason.CoverTrackID == nil || !strings.HasPrefix(eason.CoverURL, "/api/library/tracks/2/cover") {
		t.Fatalf("eason: %s", body)
	}
	if _, ok := byName["林俊杰"]; !ok {
		t.Fatalf("fallback to track artist missing: %s", body)
	}

	resp = h.do("GET", "/api/library/albums?artist=%E9%99%88%E5%A5%95%E8%BF%85", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	var albums struct {
		Albums []struct {
			Album        string `json:"album"`
			AlbumArtist  string `json:"album_artist"`
			Year         int    `json:"year"`
			TrackCount   int    `json:"track_count"`
			DurationMS   int64  `json:"duration_ms"`
			CoverTrackID *uint  `json:"cover_track_id"`
		} `json:"albums"`
		Total int `json:"total"`
	}
	decodeInto(t, body, &albums)
	if albums.Total != 2 || albums.Albums[1].Album != "U87" || albums.Albums[1].TrackCount != 2 || albums.Albums[1].Year != 2005 ||
		albums.Albums[1].DurationMS != 200000 || albums.Albums[0].CoverTrackID != nil {
		t.Fatalf("albums: %s", body)
	}
	resp = h.do("GET", "/api/library/albums?q=%E6%B1%9F%E5%8D%97&limit=1", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if !strings.Contains(body, `"total":1`) || !strings.Contains(body, "林俊杰") {
		t.Fatalf("album search: %s", body)
	}
	resp = h.do("GET", "/api/library/artists?sort=weird", nil, key, nil)
	expectStatus(t, resp, http.StatusBadRequest, "bad_request")
}

func TestDownloadJobErrorCode(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	ctx := context.Background()
	job := &db.DownloadJobModel{Platform: "fakedirect", TrackID: "1", Quality: "high", State: db.DownloadJobFailed,
		Error: "library: get download info: platform: content unavailable\nkuwo: paid track"}
	if err := h.store.CreateDownloadJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	resp := h.do("GET", "/api/downloads/"+formatJobID(job.ID), nil, map[string]string{apiKeyHeader: testAPIKey}, nil)
	body := expectStatus(t, resp, http.StatusOK, "")
	var v downloadJobDTO
	decodeInto(t, body, &v)
	if v.Status != "failed" || v.ErrorCode == nil || *v.ErrorCode != "unavailable" || v.Error == nil || v.Error.Code != "unavailable" {
		t.Fatalf("failed job: %s", body)
	}
	resp = h.do("GET", "/api/downloads", nil, map[string]string{apiKeyHeader: testAPIKey}, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if !strings.Contains(body, `"error_code":"unavailable"`) {
		t.Fatalf("list: %s", body)
	}
}

type htmlCheckPlatform struct{ *fakePlatform }

func (p *htmlCheckPlatform) CheckCookie(context.Context) (platform.CookieCheckResult, error) {
	page := "<!DOCTYPE html><html><head><title>412 Precondition Failed</title><style>body{x:y}</style></head><body><h1>请求被拦截</h1>" +
		strings.Repeat("<p>padding text</p>", 100) + "</body></html>"
	return platform.CookieCheckResult{OK: false, Message: "bilibili check failed: " + page}, nil
}

func TestAccountCheckMessageIsSanitized(t *testing.T) {
	h := newHarness(t)
	h.srv.opts.Platforms.Register(&htmlCheckPlatform{fakePlatform: &fakePlatform{name: "fakebili"}})
	admin := h.login(testAdminPassword)
	resp := h.do("POST", "/api/admin/accounts/fakebili/check", nil, h.csrf(admin), admin)
	body := expectStatus(t, resp, http.StatusOK, "")
	var v struct {
		Message string `json:"message"`
	}
	decodeInto(t, body, &v)
	if strings.ContainsAny(v.Message, "<>") || strings.Contains(v.Message, "body{") || !strings.Contains(v.Message, "412 Precondition Failed") ||
		!strings.Contains(v.Message, "请求被拦截") || len([]rune(v.Message)) > maxUpstreamMessage+1 {
		t.Fatalf("message not sanitized: %q", v.Message)
	}
}

func TestSanitizeUpstreamTextKeepsPlainMessages(t *testing.T) {
	if got := sanitizeUpstreamText("cookie valid, vip until 2027"); got != "cookie valid, vip until 2027" {
		t.Fatalf("plain text changed: %q", got)
	}
	if got := sanitizeUpstreamText("a < b and c > d"); got != "a < b and c > d" {
		t.Fatalf("comparison text changed: %q", got)
	}
}
