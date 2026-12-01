package web

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// Charts (toplists): GET /api/charts lists a platform's charts,
// GET /api/charts/{platform}/{id} pages one chart's tracks. Both read
// through platform.ToplistProvider / GetPlaylist("top:<id>") and are cached
// in memory: chart menus change a few times a day, chart contents daily.

const (
	chartMenuTTL   = 6 * time.Hour
	chartDetailTTL = 30 * time.Minute
	chartPageMax   = 100
	chartBudget    = 45 * time.Second
	// chartCacheMax caps cached chart pages; the oldest are dropped.
	chartCacheMax = 200
)

type chartCacheEntry struct {
	at   time.Time
	data any
}

type chartCache struct {
	mu      sync.Mutex
	entries map[string]chartCacheEntry
}

func newChartCache() *chartCache { return &chartCache{entries: map[string]chartCacheEntry{}} }

func (c *chartCache) get(key string, ttl time.Duration, now time.Time) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) >= ttl {
		return nil, false
	}
	return e.data, true
}

func (c *chartCache) put(key string, data any, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= chartCacheMax {
		oldest, oldestAt := "", now
		for k, e := range c.entries {
			if e.at.Before(oldestAt) {
				oldest, oldestAt = k, e.at
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = chartCacheEntry{at: now, data: data}
}

type chartPlatformDTO struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

type chartListResponse struct {
	Platform  string                  `json:"platform"`
	Platforms []chartPlatformDTO      `json:"platforms"`
	Groups    []platform.ToplistGroup `json:"groups"`
	CachedAt  time.Time               `json:"cached_at"`
}

type chartTrackDTO struct {
	Rank      int      `json:"rank"`
	Track     trackDTO `json:"track"`
	InLibrary bool     `json:"in_library"`
}

type chartDetailResponse struct {
	Platform string          `json:"platform"`
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Intro    string          `json:"intro,omitempty"`
	CoverURL string          `json:"cover_url,omitempty"`
	URL      string          `json:"url,omitempty"`
	Total    int             `json:"total"`
	Offset   int             `json:"offset"`
	Tracks   []chartTrackDTO `json:"tracks"`
	CachedAt time.Time       `json:"cached_at"`
}

// chartPlatforms lists the platforms that publish charts, the default
// platform first.
func (s *Server) chartPlatforms() []chartPlatformDTO {
	var out []chartPlatformDTO
	if s.opts.Platforms == nil {
		return out
	}
	names := s.opts.Platforms.List()
	sort.Strings(names)
	def := s.cfgString("DefaultPlatform")
	for _, name := range names {
		plat := s.opts.Platforms.Get(name)
		if _, ok := plat.(platform.ToplistProvider); !ok {
			continue
		}
		meta, _ := s.opts.Platforms.Meta(name)
		d := chartPlatformDTO{Name: name, DisplayName: meta.DisplayName}
		if d.DisplayName == "" {
			d.DisplayName = name
		}
		if name == def {
			out = append([]chartPlatformDTO{d}, out...)
		} else {
			out = append(out, d)
		}
	}
	return out
}

func (s *Server) chartProvider(name string) (string, platform.ToplistProvider, bool) {
	platName, ok := s.resolvePlatformName(name)
	if !ok {
		return "", nil, false
	}
	tp, ok := s.opts.Platforms.Get(platName).(platform.ToplistProvider)
	return platName, tp, ok
}

func (s *Server) handleChartList(w http.ResponseWriter, r *http.Request) {
	platforms := s.chartPlatforms()
	name := strings.TrimSpace(r.URL.Query().Get("platform"))
	if name == "" {
		if len(platforms) == 0 {
			writeError(w, http.StatusNotFound, "not_found", "no platform publishes charts")
			return
		}
		name = platforms[0].Name
	}
	platName, tp, ok := s.chartProvider(name)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "platform has no charts: "+name)
		return
	}
	now := s.opts.Now()
	key := "menu/" + platName
	if v, ok := s.charts.get(key, chartMenuTTL, now); ok {
		resp := v.(chartListResponse)
		resp.Platforms = platforms
		writeJSON(w, http.StatusOK, resp)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), chartBudget)
	defer cancel()
	groups, err := tp.ListToplists(ctx)
	if err != nil {
		writePlatformError(w, err)
		return
	}
	resp := chartListResponse{Platform: platName, Platforms: platforms, Groups: groups, CachedAt: now}
	s.charts.put(key, resp, now)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleChartGet(w http.ResponseWriter, r *http.Request) {
	platName, _, ok := s.chartProvider(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "platform has no charts")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || strings.ContainsAny(id, "/:") {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid chart id")
		return
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset = max(offset, 0)
	if limit <= 0 || limit > chartPageMax {
		limit = chartPageMax
	}
	resp, err := s.chartPage(r.Context(), platName, id, offset, limit)
	if err != nil {
		writePlatformError(w, err)
		return
	}
	// Library flags are per request: a download must show up at once.
	for i := range resp.Tracks {
		t := &resp.Tracks[i]
		t.InLibrary = s.libraryHit(r.Context(), platName, t.Track.ID) != nil
	}
	writeJSON(w, http.StatusOK, resp)
}

// chartPage returns one page of a chart (cached for chartDetailTTL). The
// returned value is a copy safe to modify.
func (s *Server) chartPage(ctx context.Context, platName, id string, offset, limit int) (chartDetailResponse, error) {
	now := s.opts.Now()
	key := "chart/" + platName + "/" + id + "/" + strconv.Itoa(offset) + "/" + strconv.Itoa(limit)
	if v, ok := s.charts.get(key, chartDetailTTL, now); ok {
		resp := v.(chartDetailResponse)
		resp.Tracks = append([]chartTrackDTO(nil), resp.Tracks...)
		return resp, nil
	}
	plat := s.opts.Platforms.Get(platName)
	if plat == nil {
		return chartDetailResponse{}, platform.NewNotFoundError(platName, "toplist", id)
	}
	ctx, cancel := context.WithTimeout(ctx, chartBudget)
	defer cancel()
	pctx := platform.WithPlaylistLimit(platform.WithPlaylistOffset(ctx, offset), limit)
	pl, err := plat.GetPlaylist(pctx, platform.EncodeToplistCollectionID(id))
	if err != nil {
		return chartDetailResponse{}, err
	}
	if pl == nil {
		return chartDetailResponse{}, platform.NewNotFoundError(platName, "toplist", id)
	}
	resp := chartDetailResponse{
		Platform: platName, ID: id, Title: pl.Title, Intro: pl.Description, CoverURL: pl.CoverURL, URL: pl.URL,
		Total: pl.TrackCount, Offset: offset, Tracks: make([]chartTrackDTO, 0, len(pl.Tracks)), CachedAt: now,
	}
	for i := range pl.Tracks {
		t := &pl.Tracks[i]
		if strings.TrimSpace(t.ID) == "" {
			continue
		}
		s.rememberTrack(platName, t.ID, t)
		resp.Tracks = append(resp.Tracks, chartTrackDTO{Rank: offset + i + 1, Track: toTrackDTO(t, platName)})
	}
	s.charts.put(key, resp, now)
	out := resp
	out.Tracks = append([]chartTrackDTO(nil), resp.Tracks...)
	return out, nil
}
