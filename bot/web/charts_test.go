package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/ai"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// fakeChartPlatform publishes one chart of 150 tracks, served in pages.
type fakeChartPlatform struct {
	*fakePlatform
	menuCalls, pageCalls atomic.Int32
	failMenu             bool
}

func (f *fakeChartPlatform) ListToplists(context.Context) ([]platform.ToplistGroup, error) {
	f.menuCalls.Add(1)
	if f.failMenu {
		return nil, platform.ErrRateLimited
	}
	return []platform.ToplistGroup{{Name: "官方榜", Charts: []platform.Toplist{{ID: "93", Title: "飙升榜", TrackCount: 150}}}}, nil
}

func (f *fakeChartPlatform) GetPlaylist(ctx context.Context, id string) (*platform.Playlist, error) {
	isTop, chartID := platform.ParseToplistCollectionID(id)
	if !isTop {
		return nil, platform.ErrUnsupported
	}
	if chartID != "93" {
		return nil, platform.NewNotFoundError(f.name, "toplist", chartID)
	}
	f.pageCalls.Add(1)
	offset, limit := platform.PlaylistOffsetFromContext(ctx), platform.PlaylistLimitFromContext(ctx)
	var tracks []platform.Track
	for i := offset; i < min(offset+limit, 150); i++ {
		tracks = append(tracks, platform.Track{ID: fmt.Sprint(1000 + i), Title: fmt.Sprintf("Hit %d", i+1),
			Artists: []platform.Artist{{Name: "Singer"}}, Duration: 3 * time.Minute})
	}
	return &platform.Playlist{ID: id, Title: "飙升榜", TrackCount: 150, Tracks: tracks, URL: "https://example.com/top/93"}, nil
}

func (h *harness) withCharts() *fakeChartPlatform {
	h.t.Helper()
	fp := &fakeChartPlatform{fakePlatform: &fakePlatform{name: "fakechart", info: func() *platform.DownloadInfo {
		return &platform.DownloadInfo{URL: h.upstream.URL + "/direct.mp3", Format: "mp3"}
	}}}
	h.srv.opts.Platforms.Register(fp)
	return fp
}

func TestChartsListAndDetail(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	fp := h.withCharts()
	s := h.login(testListenerPassword)

	expectStatus(t, h.do("GET", "/api/charts?platform=fakechart", nil, nil, nil), http.StatusUnauthorized, "")

	var list chartListResponse
	decodeInto(t, expectStatus(t, h.do("GET", "/api/charts?platform=fakechart", nil, nil, s), http.StatusOK, ""), &list)
	if list.Platform != "fakechart" || len(list.Groups) != 1 || list.Groups[0].Charts[0].ID != "93" {
		t.Fatalf("list: %+v", list)
	}
	found := false
	for _, p := range list.Platforms {
		found = found || p.Name == "fakechart"
	}
	if !found {
		t.Fatalf("platforms should include fakechart: %+v", list.Platforms)
	}
	decodeInto(t, expectStatus(t, h.do("GET", "/api/charts?platform=fakechart", nil, nil, s), http.StatusOK, ""), &list)
	if fp.menuCalls.Load() != 1 {
		t.Fatalf("menu should be cached, calls=%d", fp.menuCalls.Load())
	}
	expectStatus(t, h.do("GET", "/api/charts?platform=fakelist", nil, nil, s), http.StatusNotFound, "not_found")

	var page chartDetailResponse
	decodeInto(t, expectStatus(t, h.do("GET", "/api/charts/fakechart/93?offset=100&limit=100", nil, nil, s), http.StatusOK, ""), &page)
	if page.Total != 150 || page.Offset != 100 || len(page.Tracks) != 50 || page.Tracks[0].Rank != 101 ||
		page.Tracks[0].Track.ID != "1100" || page.Tracks[0].Track.Platform != "fakechart" || page.Tracks[0].InLibrary {
		t.Fatalf("page: %+v", page.Tracks[:1])
	}
	decodeInto(t, expectStatus(t, h.do("GET", "/api/charts/fakechart/93?offset=100&limit=100", nil, nil, s), http.StatusOK, ""), &page)
	if fp.pageCalls.Load() != 1 {
		t.Fatalf("chart page should be cached, calls=%d", fp.pageCalls.Load())
	}
	expectStatus(t, h.do("GET", "/api/charts/fakechart/404", nil, nil, s), http.StatusNotFound, "not_found")
	expectStatus(t, h.do("GET", "/api/charts/nope/93", nil, nil, s), http.StatusNotFound, "not_found")
}

func TestChartsPlatformError(t *testing.T) {
	h := newHarness(t)
	fp := h.withCharts()
	fp.failMenu = true
	s := h.login(testListenerPassword)
	expectStatus(t, h.do("GET", "/api/charts?platform=fakechart", nil, nil, s), http.StatusTooManyRequests, "platform_rate_limited")
}

func TestRadioChartSeed(t *testing.T) {
	h := newHarness(t)
	rec := &fakeRecommender{songs: []ai.Suggestion{{Title: "Song", Artist: "Artist"}}}
	h.withRadio(rec)
	h.withCharts()
	s := h.login(testListenerPassword)
	body := map[string]any{"seed": map[string]any{"type": "chart", "platform": "fakechart", "id": "93"}, "count": 2}
	var resp radioResponse
	decodeInto(t, expectStatus(t, h.do("POST", "/api/radio/next", body, h.csrf(s), s), http.StatusOK, ""), &resp)
	if resp.SeedType != "chart" || len(resp.Tracks) != 1 {
		t.Fatalf("resp: %+v", resp)
	}
	if !strings.Contains(rec.prompts[0], "排行榜") || !strings.Contains(rec.prompts[0], "Hit ") {
		t.Fatalf("prompt should carry chart songs:\n%s", rec.prompts[0])
	}
	bad := map[string]any{"seed": map[string]any{"type": "chart", "platform": "fakechart"}}
	expectStatus(t, h.do("POST", "/api/radio/next", bad, h.csrf(s), s), http.StatusBadRequest, "bad_request")
}
