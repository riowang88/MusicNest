package web

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/pipeline"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

const (
	defaultSearchLimit   = 20
	maxSearchLimit       = 50
	searchPlatformBudget = 8 * time.Second
)

// drmPlatforms deliver Widevine-protected streams that only the download
// pipeline can decrypt.
var drmPlatforms = map[string]struct{}{
	"applemusic": {},
	"spotify":    {},
}

type artistDTO struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
}

type albumDTO struct {
	ID    string `json:"id,omitempty"`
	Title string `json:"title"`
}

type trackDTO struct {
	Platform    string      `json:"platform"`
	ID          string      `json:"id"`
	Title       string      `json:"title"`
	Artists     []artistDTO `json:"artists"`
	Album       *albumDTO   `json:"album,omitempty"`
	DurationMS  int64       `json:"duration_ms"`
	CoverURL    string      `json:"cover_url,omitempty"`
	URL         string      `json:"url,omitempty"`
	Year        int         `json:"year,omitempty"`
	TrackNumber int         `json:"track_number,omitempty"`
	DiscNumber  int         `json:"disc_number,omitempty"`
	ISRC        string      `json:"isrc,omitempty"`
}

func toTrackDTO(t *platform.Track, fallbackPlatform string) trackDTO {
	out := trackDTO{
		Platform:    t.Platform,
		ID:          t.ID,
		Title:       t.Title,
		Artists:     make([]artistDTO, 0, len(t.Artists)),
		DurationMS:  t.Duration.Milliseconds(),
		CoverURL:    t.CoverURL,
		URL:         t.URL,
		Year:        t.Year,
		TrackNumber: t.TrackNumber,
		DiscNumber:  t.DiscNumber,
		ISRC:        t.ISRC,
	}
	if out.Platform == "" {
		out.Platform = fallbackPlatform
	}
	for _, a := range t.Artists {
		out.Artists = append(out.Artists, artistDTO{ID: a.ID, Name: a.Name})
	}
	if t.Album != nil && (t.Album.ID != "" || t.Album.Title != "") {
		out.Album = &albumDTO{ID: t.Album.ID, Title: t.Album.Title}
	}
	if out.CoverURL == "" && t.Album != nil {
		out.CoverURL = t.Album.CoverURL
	}
	return out
}

// resolvePlatformName accepts a platform name or alias.
func (s *Server) resolvePlatformName(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || s.opts.Platforms == nil {
		return "", false
	}
	if s.opts.Platforms.Get(raw) != nil {
		return raw, true
	}
	if name, ok := s.opts.Platforms.ResolveAlias(raw); ok && s.opts.Platforms.Get(name) != nil {
		return name, true
	}
	return "", false
}

func (s *Server) handlePlatforms(w http.ResponseWriter, r *http.Request) {
	type platformDTO struct {
		Name        string `json:"name"`
		DisplayName string `json:"display_name"`
		Emoji       string `json:"emoji,omitempty"`
		Search      bool   `json:"search"`
		Download    bool   `json:"download"`
		Lyrics      bool   `json:"lyrics"`
		OnlinePlay  string `json:"online_play"`
	}
	out := []platformDTO{}
	if s.opts.Platforms != nil {
		names := s.opts.Platforms.List()
		sort.Strings(names)
		for _, name := range names {
			plat := s.opts.Platforms.Get(name)
			if plat == nil {
				continue
			}
			meta, _ := s.opts.Platforms.Meta(name)
			d := platformDTO{
				Name:        name,
				DisplayName: meta.DisplayName,
				Emoji:       meta.Emoji,
				Search:      plat.SupportsSearch(),
				Download:    plat.SupportsDownload(),
				Lyrics:      plat.SupportsLyrics(),
				OnlinePlay:  "direct_or_proxy",
			}
			if d.DisplayName == "" {
				d.DisplayName = name
			}
			if _, drm := drmPlatforms[name]; drm {
				d.OnlinePlay = "download_required"
			}
			out = append(out, d)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"platforms":        out,
		"default_platform": s.cfgString("DefaultPlatform"),
	})
}

type searchResult struct {
	Platform string     `json:"platform"`
	Tracks   []trackDTO `json:"tracks"`
	Error    *apiError  `json:"error,omitempty"`
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "q is required")
		return
	}
	limit := defaultSearchLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be a positive integer")
			return
		}
		limit = min(n, maxSearchLimit)
	}

	var names []string
	if raw := strings.TrimSpace(r.URL.Query().Get("platform")); raw != "" {
		seen := map[string]struct{}{}
		for _, part := range strings.Split(raw, ",") {
			if strings.TrimSpace(part) == "" {
				continue
			}
			name, ok := s.resolvePlatformName(part)
			if !ok {
				writeError(w, http.StatusBadRequest, "bad_request", "unknown platform: "+strings.TrimSpace(part))
				return
			}
			if _, dup := seen[name]; !dup {
				seen[name] = struct{}{}
				names = append(names, name)
			}
		}
	} else {
		names = s.searchOrder()
	}

	results := make([]searchResult, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			res := searchResult{Platform: name, Tracks: []trackDTO{}}
			plat := s.opts.Platforms.Get(name)
			if plat == nil || !plat.SupportsSearch() {
				res.Error = &apiError{Code: "not_supported", Message: "platform does not support search"}
				results[i] = res
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), searchPlatformBudget)
			defer cancel()
			tracks, err := plat.Search(ctx, q, limit)
			if err != nil {
				_, code := platformErrorStatus(err)
				res.Error = &apiError{Code: code, Message: err.Error()}
				results[i] = res
				return
			}
			for j := range tracks {
				if len(res.Tracks) >= limit {
					break
				}
				if strings.TrimSpace(tracks[j].ID) == "" {
					continue
				}
				res.Tracks = append(res.Tracks, toTrackDTO(&tracks[j], name))
				// Remembered so a download started from this result gets
				// its title even when the catalog lookup fails (paid tracks).
				s.rememberTrack(name, tracks[j].ID, &tracks[j])
			}
			results[i] = res
		}(i, name)
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"query": q, "results": results})
}

// searchOrder is default platform, fallback, then the rest sorted by name.
func (s *Server) searchOrder() []string {
	searchable := pipeline.SearchPlatforms(s.opts.Platforms)
	sort.Strings(searchable)
	set := make(map[string]struct{}, len(searchable))
	for _, n := range searchable {
		set[n] = struct{}{}
	}
	out := make([]string, 0, len(searchable))
	used := map[string]struct{}{}
	for _, n := range []string{s.cfgString("DefaultPlatform"), s.cfgString("SearchFallbackPlatform")} {
		if _, ok := set[n]; ok {
			if _, dup := used[n]; !dup {
				out = append(out, n)
				used[n] = struct{}{}
			}
		}
	}
	for _, n := range searchable {
		if _, dup := used[n]; !dup {
			out = append(out, n)
		}
	}
	return out
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "q is required")
		return
	}
	resolver := &pipeline.Resolver{
		Platforms:        s.opts.Platforms,
		FallbackPlatform: s.cfgString("SearchFallbackPlatform"),
	}
	defaultPlatform := s.cfgString("DefaultPlatform")
	platName, trackID, ok := resolver.ResolveQuery(r.Context(), q, func() string { return defaultPlatform })
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "could not resolve query to a track")
		return
	}
	out := map[string]any{"platform": platName, "track_id": trackID, "track": nil}
	if track, err := s.getFetcher().Track(r.Context(), s.opts.Platforms, platName, trackID); err == nil && track != nil {
		out["track"] = toTrackDTO(track, platName)
		s.rememberTrack(platName, trackID, track)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleTrack(w http.ResponseWriter, r *http.Request) {
	platName, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "track id is required")
		return
	}
	track, err := s.getFetcher().Track(r.Context(), s.opts.Platforms, platName, id)
	if err != nil {
		writePlatformError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"track": toTrackDTO(track, platName)})
}
