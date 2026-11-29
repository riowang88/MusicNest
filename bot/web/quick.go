package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/library"
)

// handleQuick is the one-shot endpoint for smart speakers and Shortcuts:
// resolve q, then either hand back a playable URL or queue a download.
func (s *Server) handleQuick(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("q"))
	if query == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "q is required")
		return
	}
	action := strings.ToLower(strings.TrimSpace(q.Get("action")))
	if action == "" {
		action = "play"
	}
	if action != "play" && action != "download" {
		writeError(w, http.StatusBadRequest, "bad_request", "action must be play or download")
		return
	}
	qualityRaw := strings.TrimSpace(q.Get("quality"))
	explicit := ""
	names := s.searchOrder()
	if raw := strings.TrimSpace(q.Get("platform")); raw != "" {
		name, known := s.resolvePlatformName(raw)
		if !known {
			writeError(w, http.StatusBadRequest, "bad_request", "unknown platform: "+raw)
			return
		}
		explicit, names = name, []string{name}
	}
	keyword := !strings.Contains(query, "://")

	var platName, trackID string
	ok := false
	if action == "play" && keyword {
		// A speaker asking for a song it already has plays the local copy.
		platName, trackID, ok = s.libraryMatch(r.Context(), query, explicit)
	}
	if !ok {
		if explicit != "" {
			// Links and IDs of that platform resolve as usual; anything else
			// is a keyword search on that platform only.
			platName, trackID, ok = s.resolveQuery(r.Context(), explicit+" "+query)
			if ok && platName != explicit {
				ok = false
			}
		} else {
			platName, trackID, ok = s.resolveQuery(r.Context(), query)
		}
		switch {
		case action == "play" && keyword && (!ok || !s.playableOnline(r.Context(), platName, trackID, qualityRaw)):
			// The first search hit can be a paid, region-locked or DRM
			// track; a speaker needs one that actually streams.
			if p, id, found := s.searchPlayable(r.Context(), names, query, qualityRaw); found {
				platName, trackID, ok = p, id, true
			}
		case !ok && explicit != "":
			platName, trackID, ok = s.searchFirst(r.Context(), names, query)
		}
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "could not resolve query to a track")
		return
	}

	if action == "download" {
		if !s.libraryEnabled() {
			writeError(w, http.StatusServiceUnavailable, "library_disabled", "music library is not available (check LibraryDir)")
			return
		}
		quality, err := s.parseQualityOr(qualityRaw, s.defaultDownloadQuality())
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid quality: "+qualityRaw)
			return
		}
		job, status, code, err := s.enqueue(r.Context(), platName, trackID, quality)
		if err != nil {
			writeError(w, status, code, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, s.jobDTO(r.Context(), job))
		return
	}

	playPath := "/api/play/" + url.PathEscape(platName) + "/" + escapeSegments(trackID)
	params := url.Values{}
	// A speaker fetches the URL without our headers or cookies, so it carries
	// the API key the caller used. Session callers get a key-less URL (their
	// browser sends the cookie).
	if p := principalFrom(r.Context()); p != nil && p.Via == viaAPIKey {
		params.Set("key", requestAPIKey(r, true))
	}
	if qualityRaw != "" {
		params.Set("quality", qualityRaw)
	}
	if enc := params.Encode(); enc != "" {
		playPath += "?" + enc
	}

	if strings.EqualFold(q.Get("format"), "json") {
		out := map[string]any{
			"platform":   platName,
			"track_id":   trackID,
			"url":        absoluteURL(r, playPath),
			"track":      nil,
			"in_library": false,
		}
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		if t, err := s.getFetcher().Track(ctx, s.opts.Platforms, platName, trackID); err == nil && t != nil {
			out["track"] = toTrackDTO(t, platName)
		}
		if s.libraryEnabled() {
			if row, err := s.opts.Data.GetLibraryTrack(r.Context(), platName, trackID); err == nil && row != nil {
				out["in_library"] = true
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, playPath, http.StatusFound)
}

func escapeSegments(id string) string {
	parts := strings.Split(id, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// absoluteURL builds an absolute URL for p on the host the client used.
func absoluteURL(r *http.Request, p string) string {
	scheme := "http"
	if requestIsHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host + p
}

// handleOnlineLyrics returns lyrics for any track: the library sidecar when
// the track is downloaded, otherwise the platform's lyrics converted to LRC.
func (s *Server) handleOnlineLyrics(w http.ResponseWriter, r *http.Request) {
	platName, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	trackID := strings.TrimSpace(r.PathValue("id"))
	if trackID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "track id is required")
		return
	}
	format, ok := lyricsFormat(w, r)
	if !ok {
		return
	}
	if s.libraryEnabled() {
		if row, err := s.opts.Data.GetLibraryTrack(r.Context(), platName, trackID); err == nil && row != nil {
			if text, err := s.readLibraryLyrics(row); err == nil {
				writeLyrics(w, format, text, "library")
				return
			}
		}
	}
	plat := s.opts.Platforms.Get(platName)
	if plat == nil || !plat.SupportsLyrics() {
		writeError(w, http.StatusConflict, "not_supported", platName+" does not provide lyrics")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	lyrics, err := plat.GetLyrics(ctx, trackID)
	if err != nil {
		writePlatformError(w, err)
		return
	}
	// JSON always carries the translation (a separate field the player can
	// hide); LRC merges it only on request, like the library sidecar setting.
	translation := format == "json" || r.URL.Query().Get("translation") == "1"
	text := library.RenderLRC(lyrics, platName, translation)
	if strings.TrimSpace(text) == "" {
		writeError(w, http.StatusNotFound, "not_found", "no lyrics")
		return
	}
	writeLyrics(w, format, text, "online")
}

// libraryMatch finds the newest library track matching every term of query,
// limited to onlyPlatform when set.
func (s *Server) libraryMatch(ctx context.Context, query, onlyPlatform string) (string, string, bool) {
	if !s.libraryEnabled() {
		return "", "", false
	}
	rows, _, err := s.opts.Data.ListLibraryTracksFiltered(ctx, db.LibraryTrackQuery{Q: query, Limit: 20})
	if err != nil {
		return "", "", false
	}
	for _, row := range rows {
		if onlyPlatform != "" && row.Platform != onlyPlatform {
			continue
		}
		if _, _, err := s.libraryFile(row.RelPath); err == nil {
			return row.Platform, row.TrackID, true
		}
	}
	return "", "", false
}

// playableOnline reports whether /api/play can stream the track without
// downloading it first (not DRM, the platform hands out a URL, no custom
// downloader).
func (s *Server) playableOnline(ctx context.Context, platName, trackID, qualityRaw string) bool {
	if _, drm := drmPlatforms[platName]; drm {
		return false
	}
	fallback := s.cfgString("OnlinePlayQuality")
	if fallback == "" {
		fallback = "high"
	}
	quality, err := s.parseQualityOr(qualityRaw, fallback)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, err := s.getFetcher().DownloadInfo(ctx, s.opts.Platforms, platName, trackID, quality)
	if err != nil || info == nil || info.Downloader != nil {
		return false
	}
	return strings.TrimSpace(info.URL) != "" || len(info.CandidateURLs) > 0
}

// searchPlayable returns the first search hit, across names in order, that
// playableOnline accepts.
func (s *Server) searchPlayable(ctx context.Context, names []string, keyword, qualityRaw string) (string, string, bool) {
	deadline := time.Now().Add(25 * time.Second)
	for _, name := range names {
		if _, drm := drmPlatforms[name]; drm {
			continue
		}
		plat := s.opts.Platforms.Get(name)
		if plat == nil || !plat.SupportsSearch() {
			continue
		}
		if time.Now().After(deadline) {
			break
		}
		sctx, cancel := context.WithTimeout(ctx, searchPlatformBudget)
		tracks, err := plat.Search(sctx, keyword, 5)
		cancel()
		if err != nil {
			continue
		}
		// Check this platform's hits concurrently, keep search order.
		ok := make([]bool, len(tracks))
		var wg sync.WaitGroup
		for i := range tracks {
			id := strings.TrimSpace(tracks[i].ID)
			if id == "" {
				continue
			}
			wg.Add(1)
			go func(i int, id string) {
				defer wg.Done()
				ok[i] = s.playableOnline(ctx, name, id, qualityRaw)
			}(i, id)
		}
		wg.Wait()
		for i := range tracks {
			if ok[i] {
				return name, strings.TrimSpace(tracks[i].ID), true
			}
		}
	}
	return "", "", false
}

// searchFirst searches the given platforms in order and returns the first hit.
func (s *Server) searchFirst(ctx context.Context, names []string, keyword string) (string, string, bool) {
	if keyword == "" || strings.Contains(keyword, "://") {
		return "", "", false
	}
	deadline := time.Now().Add(20 * time.Second)
	for _, name := range names {
		if time.Now().After(deadline) {
			break
		}
		plat := s.opts.Platforms.Get(name)
		if plat == nil || !plat.SupportsSearch() {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, searchPlatformBudget)
		tracks, err := plat.Search(sctx, keyword, 3)
		cancel()
		if err != nil {
			continue
		}
		for _, t := range tracks {
			if id := strings.TrimSpace(t.ID); id != "" {
				return name, id, true
			}
		}
	}
	return "", "", false
}
